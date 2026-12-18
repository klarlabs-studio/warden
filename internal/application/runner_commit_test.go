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
func newCommitRunner(t *testing.T, wtHead string) (*Runner, *fakeGit, *fakeForge, *[]string) {
	t.Helper()
	git := &fakeGit{root: t.TempDir(), branch: "feature", head: "h1", wt: &fakeWorktree{dir: "/wt", headSHA: wtHead}}
	cfg := prePushCfg()
	cfg.Status = domain.StatusConfig{Enabled: boolPtr(true)}
	cfg.PR = domain.PRConfig{Enabled: true}
	forge := &fakeForge{available: true}
	r := newRunner(t, git, &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}, fakeApprover{approve: true}, domain.Config{})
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
	if !slices.Equal(git.seededAt, []string{"m1"}) {
		t.Errorf("worktree seeded at %v, want [m1]", git.seededAt)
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
	if git.wroteNote || git.pushed || len(git.seededAt) != 0 {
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
