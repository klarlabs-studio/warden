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

func TestE2E_RebasedPushMovesIndexAndWorktreeWithTheBranch(t *testing.T) {
	h, remote := behindNewBranch(t)
	before := h.git("rev-parse", "HEAD")

	out, _ := h.gitTry("push", "-u", "origin", "feature")
	after := h.git("rev-parse", "HEAD")
	if after == before {
		t.Fatalf("expected the gate to rebase and push a new commit; HEAD stayed at %s:\n%s", before, out)
	}
	if got := remoteFeature(t, remote); got != after {
		t.Fatalf("remote feature = %s, want the pushed %s:\n%s", got, after, out)
	}
	if st := h.git("status", "--porcelain", "--untracked-files=no"); st != "" {
		t.Errorf("after the push the worktree differs from HEAD (phantom diff):\n%s", st)
	}
	if index, head := h.git("write-tree"), h.git("rev-parse", "HEAD^{tree}"); index != head {
		t.Errorf("index tree %s != HEAD tree %s: the index was left at the pre-rebase commit", index, head)
	}
	if got := strings.TrimSpace(h.git("show", "HEAD:other.txt")); got != "teammate" {
		t.Errorf("HEAD does not contain the base's change: %q", got)
	}
}

func TestE2E_RebasedPushKeepsAnUnrelatedUncommittedEdit(t *testing.T) {
	h, _ := behindNewBranch(t)
	h.write("a.txt", "edited, not committed\n")

	out, _ := h.gitTry("push", "-u", "origin", "feature")
	if st := h.git("status", "--porcelain", "--untracked-files=no"); st != "M a.txt" {
		t.Errorf("want only the developer's own edit left in the worktree, got:\n%s\n%s", st, out)
	}
	if got := h.git("show", ":a.txt"); got != "base" {
		t.Errorf("the index entry for a.txt = %q, want HEAD's", got)
	}
	if index, head := h.git("write-tree"), h.git("rev-parse", "HEAD^{tree}"); index != head {
		t.Errorf("index tree %s != HEAD tree %s", index, head)
	}
}
