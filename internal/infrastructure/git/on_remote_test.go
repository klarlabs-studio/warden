package git

import (
	"context"
	"testing"
)

func TestOnRemoteBranch(t *testing.T) {
	bare, a, b, _, _ := twoWriters(t)
	// A clone checks main out only where git's default branch is main too.
	for _, r := range []*Repo{a, b} {
		gitRun(t, r.Dir, "checkout", "-q", "-B", "work", "origin/main")
		gitRun(t, r.Dir, "commit", "--allow-empty", "--no-verify", "-m", "work in "+r.Dir)
	}
	base, mine, theirs := gitRev(t, a.Dir, "origin/main"), gitRev(t, a.Dir, "HEAD"), gitRev(t, b.Dir, "HEAD")
	check := func(what, commit string, want bool) {
		t.Helper()
		got, err := a.OnRemoteBranch(context.Background(), "origin", commit)
		if err != nil || got != want {
			t.Errorf("%s: %v, %v; want %v", what, got, err, want)
		}
	}
	check("the tip of a branch", base, true)
	check("a commit never pushed", mine, false)

	gitRun(t, a.Dir, "push", "origin", "HEAD:refs/heads/topic")
	gitRun(t, a.Dir, "commit", "--allow-empty", "--no-verify", "-m", "next")
	gitRun(t, a.Dir, "push", "origin", "HEAD:refs/heads/topic")
	check("below the tip of a branch", mine, true)

	// Somebody else moved main on; this clone does not have that commit.
	gitRun(t, b.Dir, "push", "origin", "HEAD:refs/heads/main")
	gitRun(t, bare, "update-ref", "-d", "refs/heads/topic")
	check("below a tip this clone does not have", base, true)
	check("only on a branch that was deleted since", mine, false)

	// The branch was set back; this clone still remembers it further on.
	gitRun(t, bare, "update-ref", "refs/heads/topic", base)
	check("dropped from the branch since", mine, false)

	// A tag or a note is no branch.
	gitRun(t, a.Dir, "push", "origin", mine+":refs/tags/v1")
	check("only a tag", mine, false)

	if _, err := a.OnRemoteBranch(context.Background(), "nowhere", theirs); err == nil {
		t.Error("a remote that cannot be asked must be an error, not a no")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if on, err := a.OnRemoteBranch(ctx, "origin", base); on || err == nil {
		t.Errorf("cancelled: %v, %v; want an error", on, err)
	}
}
