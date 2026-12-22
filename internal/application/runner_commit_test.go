package application

import (
	"context"
	"errors"
	"slices"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// A run of Settings.Commit gates a merge result the gate built (ADR 0012):
// a commit on no branch, which is not HEAD. Everything the record says must
// be about that commit, and nothing may move.
func newCommitRunner(t *testing.T, wtHead string) (*Runner, *depFreeGit, *fakeForge, *[]string) {
	t.Helper()
	git := &depFreeGit{fakeGit: &fakeGit{root: t.TempDir(), branch: "feature", head: "h1", wt: &fakeWorktree{dir: "/wt", headSHA: wtHead}}}
	cfg := prePushCfg()
	cfg.Status = domain.StatusConfig{Enabled: boolPtr(true)}
	cfg.PR = domain.PRConfig{Enabled: true}
	forge := &fakeForge{available: true}
	r := newRunner(t, git.fakeGit, &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}, fakeApprover{approve: true}, domain.Config{})
	r.Git = git
	// The checkout's configuration must not be the one used: it is H's,
	// and the merge result carries the base's changes too.
	r.Configs = fakeConfigs{err: errors.New("the checkout's configuration was read")}
	var read []string
	r.ConfigAt = func(rev string) (domain.Config, error) {
		read = append(read, rev)
		return cfg, nil
	}
	r.Forge = forge
	r.Signer = newFakeSigner(t)
	r.Settings.AttestOnly = true
	r.Settings.Commit = "m1"
	return r, git, forge, &read
}

func TestRunner_GatesTheNamedCommit(t *testing.T) {
	r, git, forge, read := newCommitRunner(t, "m1")
	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != domain.OutcomePassed || res.Provenance != "published" {
		t.Fatalf("outcome %s, provenance %q", res.Outcome, res.Provenance)
	}
	if !slices.Equal(*read, []string{"m1"}) {
		t.Errorf("configuration read at %v, want [m1]", *read)
	}
	if !slices.Equal(git.depFreeAt, []string{"m1"}) || len(git.seededAt) != 0 {
		t.Errorf("worktree seeded dependency-free at %v and with the checkout's dependencies at %v; want [m1] and none",
			git.depFreeAt, git.seededAt)
	}
	if !slices.Equal(git.mergeBasesOf, []string{"m1 origin/feature"}) || !slices.Equal(git.diffsBetween, []string{"base..m1"}) {
		t.Errorf("diff measured from %v / %v, want the named commit's", git.mergeBasesOf, git.diffsBetween)
	}
	if len(git.diffBases) != 0 || len(git.mergeBaseRefs) != 0 {
		t.Errorf("HEAD's diff was measured: %v %v", git.diffBases, git.mergeBaseRefs)
	}
	if !git.wroteNote || git.note.CommitSHA != "m1" || !git.note.Attests("m1") || !git.note.VerifySignature() {
		t.Fatalf("note bound to %q (wrote %v); want a signed record of m1", git.note.CommitSHA, git.wroteNote)
	}
	if git.pushed || res.PushPerformed {
		t.Error("a named commit is on no branch: nothing may be pushed but the note")
	}
	if !git.notesPushed {
		t.Error("the note must be published")
	}
	if forge.called || len(forge.statuses) != 0 {
		t.Errorf("a status or PR was posted for a commit no forge builds: %+v", forge.statuses)
	}
	if res.Status != nil {
		t.Errorf("no status is meant for a named commit, yet the result reports %+v", *res.Status)
	}
}

// A step that rewrote the tree checked a commit that is not the named one:
// attesting it would be the false claim the mode exists to avoid.
func TestRunner_NamedCommitRefusesARewrite(t *testing.T) {
	r, git, _, _ := newCommitRunner(t, "rewritten")
	res, err := r.Run(context.Background(), domain.PrePush)
	if err == nil && res.Outcome == domain.OutcomePassed {
		t.Fatal("a rewritten tree was attested as the named commit")
	}
	if git.wroteNote {
		t.Fatalf("a note was written for %s", git.note.CommitSHA)
	}
}

func TestRunner_NamedCommitNeedsAttestOnlyAndPrePush(t *testing.T) {
	r, git, _, _ := newCommitRunner(t, "m1")
	r.Settings.AttestOnly = false
	if _, err := r.Run(context.Background(), domain.PrePush); !errors.Is(err, ErrCommitNeedsAttestOnly) {
		t.Fatalf("err = %v, want ErrCommitNeedsAttestOnly", err)
	}
	if git.wroteNote || git.pushed || len(git.seededAt) != 0 || len(git.depFreeAt) != 0 {
		t.Fatal("a refused run must do nothing")
	}

	r, _, _, _ = newCommitRunner(t, "m1")
	if _, err := r.Run(context.Background(), domain.PreCommit); err == nil {
		t.Fatal("a pre-commit run of a named commit must be refused")
	}

	r, _, _, _ = newCommitRunner(t, "m1")
	r.ConfigAt = nil
	if _, err := r.Run(context.Background(), domain.PrePush); err == nil {
		t.Fatal("without a way to read the commit's configuration, the run must fail, not fall back to the checkout's")
	}
}

// depFreeGit is a fakeGit that can seed dependency-free worktrees, recording
// the revision each was seeded at.
type depFreeGit struct {
	*fakeGit
	depFreeAt []string
}

func (g *depFreeGit) SeedDependencyFreeWorktree(_ domain.Hook, ref string) (Worktree, error) {
	g.depFreeAt = append(g.depFreeAt, ref)
	return g.wt, nil
}

func (g *depFreeGit) SeedDependencyFreeSnapshot(string, string) (Worktree, error) {
	return nil, errors.New("a named commit is seeded from the commit, not a snapshot")
}

func (g *depFreeGit) SnapshotDiffStats(string, string) (domain.DiffStats, error) {
	return domain.DiffStats{}, errors.New("a named commit has no snapshot")
}

// A merge result's tree carries the base's lockfiles, but the checkout's
// installed packages are H's. Exposing them would run M”s checks on
// dependencies M' does not specify, so a named commit's worktree exposes
// none, and no drift against the checkout is recorded: nothing was taken
// from it.
func TestRunner_NamedCommitExposesNoCheckoutDependencies(t *testing.T) {
	r, git, _, _ := newCommitRunner(t, "m1")
	r.DepDrift = fakeDepDrift{drifts: []domain.DepDrift{{Lockfile: "package-lock.json"}}}
	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil || res.Outcome != domain.OutcomePassed {
		t.Fatalf("run: %v %s", err, res.Outcome)
	}
	if len(git.seededAt) != 0 || !slices.Equal(git.depFreeAt, []string{"m1"}) {
		t.Fatalf("seeded with the checkout's dependencies at %v, dependency-free at %v", git.seededAt, git.depFreeAt)
	}
	if len(git.note.DependenciesDrifted) != 0 {
		t.Errorf("drift against the checkout recorded for a worktree that exposed none of it: %+v", git.note.DependenciesDrifted)
	}

	// An adapter that cannot seed without the checkout's dependencies cannot
	// gate a named commit: fail, never fall back to exposing them.
	r, plain, _, _ := newCommitRunner(t, "m1")
	r.Git = plain.fakeGit
	if _, err := r.Run(context.Background(), domain.PrePush); err == nil {
		t.Fatal("a named commit was gated in a worktree exposing the checkout's dependencies")
	}
	if len(plain.seededAt) != 0 || plain.wroteNote {
		t.Fatalf("fell back: seeded %v, wrote note %v", plain.seededAt, plain.wroteNote)
	}
}
