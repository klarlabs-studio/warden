package e2e

import (
	"strings"
	"testing"
)

// These scenarios pin #425. When the gate's rebase step replaces the pushed
// commit and warden pushes the replacement, the checked-out branch moves to it.
// The index and working tree have to move with it: left behind at the old
// commit, `git status` shows a staged revert of everything the rebase brought
// in, and the next `git commit` silently undoes the base branch's changes.

// behindNewBranch makes feature, one commit ahead of the old main and behind
// the current one, never pushed — so the gate's rebase is not a force-update
// and warden pushes the rebased commit.
func behindNewBranch(t *testing.T) (*harness, string) {
	t.Helper()
	h, remote := pushRepo(t)
	h.git("switch", "-c", "feature")
	h.write("f.txt", "one\n")
	h.git("add", "f.txt")
	h.git("commit", "--no-verify", "-m", "feature one")
	h.git("switch", "main")
	h.write("other.txt", "teammate\n")
	h.git("add", "other.txt")
	h.git("commit", "--no-verify", "-m", "teammate change")
	h.git("push", "--no-verify", "origin", "main")
	h.git("switch", "feature")
	return h, remote
}

// #462: the gate never rebases or pushes on its own. A new branch behind its
// base that merges cleanly is pushed exactly as the developer committed it, by
// git (exit 0, not warden's exit 3), and the local branch, index and worktree
// are left where they were.
func TestE2E_PushOfABranchBehindItsBaseIsNotRebased(t *testing.T) {
	t.Parallel()
	h, remote := behindNewBranch(t)
	h.write("a.txt", "edited, not committed\n")
	before := h.git("rev-parse", "HEAD")

	out, code := h.gitTry("push", "-u", "origin", "feature")
	if code != 0 {
		t.Fatalf("a branch behind its base that merges cleanly must push, got %d:\n%s", code, out)
	}
	if after := h.git("rev-parse", "HEAD"); after != before {
		t.Fatalf("the gate moved the local branch from %s to %s:\n%s", before, after, out)
	}
	if got := remoteFeature(t, remote); got != before {
		t.Fatalf("remote feature = %s, want the developer's own %s (the gate pushed a rewrite):\n%s", got, before, out)
	}
	if strings.Contains(out, "push_performed=true") {
		t.Errorf("warden pushed on its own; git must do the developer's push:\n%s", out)
	}
	if st := h.git("status", "--porcelain", "--untracked-files=no"); st != "M a.txt" {
		t.Errorf("want only the developer's own edit left in the worktree, got:\n%s", st)
	}
}

// A branch that conflicts with its base is refused with the commands to bring
// it up to date; nothing is pushed and nothing local moves.
func TestE2E_PushOfABranchThatConflictsWithItsBaseIsRefusedWithTheCommand(t *testing.T) {
	t.Parallel()
	h, remote := pushRepo(t)
	h.git("switch", "-c", "feature")
	h.write("a.txt", "feature\n")
	h.git("commit", "--no-verify", "-am", "feature edits a")
	h.git("switch", "main")
	h.write("a.txt", "teammate\n")
	h.git("commit", "--no-verify", "-am", "teammate edits a")
	h.git("push", "--no-verify", "origin", "main")
	h.git("switch", "feature")
	tip := h.git("rev-parse", "HEAD")

	out, code := h.gitTry("push", "-u", "origin", "feature")
	if code == 0 {
		t.Fatalf("a branch that conflicts with its base must be refused:\n%s", out)
	}
	if got := strings.TrimSpace(gitIn(t, remote, "branch", "--list", "feature")); got != "" {
		t.Fatalf("the refused branch reached the remote:\n%s", out)
	}
	if got := h.git("rev-parse", "HEAD"); got != tip {
		t.Errorf("local feature moved to %s, want %s", got, tip)
	}
	for _, want := range []string{"conflicts with origin/main", "git merge origin/main", "git rebase origin/main"} {
		if !strings.Contains(out, want) {
			t.Errorf("the refusal should contain %q:\n%s", want, out)
		}
	}
}
