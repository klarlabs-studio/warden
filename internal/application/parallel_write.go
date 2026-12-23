package application

import (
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
// steps, for which the race may be the cause. When a tracked file changed it
// also notes the message on run, so the push's refusal to attest a dirty tree
// can name the cause; a tree a later step leaves clean is not refused.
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
	tracked, untracked := g.before.Changes(after)
	if len(tracked)+len(untracked) == 0 {
		return
	}
	msg := domain.ParallelWriteMessage(g.shared, append(tracked, untracked...), failed)
	run.Warn(msg)
	if len(tracked) > 0 {
		run.NoteTrackedWrite(domain.ParallelWriteMessage(g.shared, tracked, nil))
	}
}
