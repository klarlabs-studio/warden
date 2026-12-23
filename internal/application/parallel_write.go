package application

import (
	"slices"
	"strings"

	"go.klarlabs.de/warden/internal/domain"
)

// sharedWriteGuard checks whether the steps of a parallel batch that share the
// canonical worktree wrote to it. It takes one snapshot when made and one in
// check. With fewer than two shared steps nothing can race, so it takes none.
type sharedWriteGuard struct {
	wt     Worktree
	shared []domain.StepName
	before domain.WorktreeSnapshot
	err    error
}

func newSharedWriteGuard(batch []domain.StepName, wt Worktree, reg *worktreeRegistry, iso *agentIsolation) *sharedWriteGuard {
	g := &sharedWriteGuard{wt: wt}
	if wt == nil {
		return g
	}
	for _, s := range batch {
		if !iso.isolated(s) && reg.dirFor(s) == "" {
			g.shared = append(g.shared, s)
		}
	}
	if len(g.shared) < 2 {
		g.shared = nil
		return g
	}
	g.before, g.err = wt.ChangeSnapshot()
	return g
}

// check takes the second snapshot and, when the shared steps changed the
// worktree, records a warning on run. It never fails the run: nothing that
// passes today may start failing (#535). failed names the batch's failing
// steps; only the shared ones can have been hit by the race, so only they are
// named as its possible victims. When tracked files changed, the batch and
// those files are noted on run, so the push's refusal to attest a dirty tree
// can name the ones still dirty then.
func (g *sharedWriteGuard) check(run *domain.Run, failed []domain.StepName) {
	if g.shared == nil {
		return
	}
	if g.err != nil {
		run.Warn("could not check whether the parallel steps " + domain.JoinSteps(g.shared) + " wrote to their shared worktree: " + g.err.Error())
		return
	}
	after, err := g.wt.ChangeSnapshot()
	if err != nil {
		run.Warn("could not check whether the parallel steps " + domain.JoinSteps(g.shared) + " wrote to their shared worktree: " + err.Error())
		return
	}
	d := g.before.Diff(after)
	if d.Empty() {
		return
	}
	var victims []domain.StepName
	for _, s := range failed {
		if slices.Contains(g.shared, s) {
			victims = append(victims, s)
		}
	}
	run.Warn(domain.ParallelWriteMessage(g.shared, d, victims))
	if len(d.Tracked) > 0 {
		run.NoteTrackedWrite(domain.TrackedWrite{Batch: g.shared, Paths: d.Tracked})
	}
}

// parallelWriteCause names, for the refusal to attest a dirty tree, the
// parallel batches whose tracked writes are still dirty in wt. Files a later
// step restored are not named; with none left it returns "" and the refusal
// stays today's plain one.
func parallelWriteCause(run *domain.Run, wt Worktree) string {
	writes := run.TrackedWrites()
	if len(writes) == 0 {
		return ""
	}
	now, err := wt.ChangeSnapshot()
	if err != nil {
		return ""
	}
	var causes []string
	for _, w := range writes {
		var still []string
		for _, p := range w.Paths {
			if e, ok := now.Paths[p]; ok && e.Tracked {
				still = append(still, p)
			}
		}
		if len(still) > 0 {
			causes = append(causes, domain.ParallelWriteMessage(w.Batch, domain.SnapshotDiff{Tracked: still}, nil))
		}
	}
	return strings.Join(causes, "; ")
}
