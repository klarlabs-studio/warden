package e2e

import (
	"os/exec"
	"strings"
	"testing"
)

// These scenarios pin #409: the pre-push gate must never rewrite a branch's
// published history unless the developer asked for that rewrite.
//
// Git itself is the witness for "asked". For a push that does not fast-forward
// the remote, git runs the pre-push hook only when the developer forced it
// (`--force`, `--force-with-lease`, `+refspec`); an unforced non-fast-forward ref
// is rejected before the hook and never reaches it. So a rewrite that is already
// in the developer's commit carries consent, and a rewrite that only appears
// after the gate's own rebase step does not.

// pushRepo is a work repo with a bare remote, main published, origin/HEAD set
// (so the rebase step has an integration base) and the gate installed.
func pushRepo(t *testing.T) (h *harness, remote string) {
	t.Helper()
	remote = t.TempDir()
	if out, err := exec.Command("git", "init", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v %s", err, out)
	}
	h = newHarness(t)
	h.git("remote", "add", "origin", remote)
	h.write("a.txt", "base\n")
	h.git("add", "a.txt")
	h.git("commit", "--no-verify", "-m", "init")
	h.git("branch", "-M", "main")
	h.git("push", "--no-verify", "-u", "origin", "main")
	h.git("remote", "set-head", "origin", "main")
	h.write(".warden.yaml", cfgLintTestPass)
	h.git("add", ".warden.yaml")
	h.git("commit", "--no-verify", "-m", "adopt warden")
	h.git("push", "--no-verify", "origin", "main")
	h.warden("init")
	return h, remote
}

// advanceMain lands a commit on the remote's main that the feature branch does
// not have, the way a teammate's merged PR does.
func advanceMain(t *testing.T, h *harness) {
	t.Helper()
	h.git("switch", "main")
	h.write("other.txt", "teammate\n")
	h.git("add", "other.txt")
	h.git("commit", "--no-verify", "-m", "teammate change")
	h.git("push", "--no-verify", "origin", "main")
}

// publishFeature creates feature off main with one commit and publishes it
// without the gate, standing in for an earlier gated push.
func publishFeature(t *testing.T, h *harness) string {
	t.Helper()
	h.git("switch", "-c", "feature")
	h.write("f.txt", "one\n")
	h.git("add", "f.txt")
	h.git("commit", "--no-verify", "-m", "feature one")
	h.git("push", "--no-verify", "-u", "origin", "feature")
	return h.git("rev-parse", "HEAD")
}

func remoteRef(t *testing.T, remote, ref string) string {
	t.Helper()
	return strings.TrimSpace(gitIn(t, remote, "rev-parse", ref))
}

// The scenario reported in #409: bring a PR branch up to date by merging main,
// then a plain `git push`. The merge commit is what the developer pushed and it
// fast-forwards the remote, so that is what must land, unchanged.
func TestE2E_PushOfAMergeCommitIsNotRewritten(t *testing.T) {
	h, remote := pushRepo(t)
	publishFeature(t, h)
	advanceMain(t, h)
	h.git("switch", "feature")
	h.git("merge", "--no-verify", "--no-edit", "main")
	merge := h.git("rev-parse", "HEAD")

	out, code := h.gitTry("push", "origin", "feature")
	if code != 0 {
		t.Fatalf("pushing a merge that fast-forwards the remote must pass, got %d:\n%s", code, out)
	}
	if got := remoteRef(t, remote, "feature"); got != merge {
		t.Fatalf("remote feature = %s, want the pushed merge commit %s (the gate rewrote it):\n%s", got, merge, out)
	}
	if got := h.git("rev-parse", "feature"); got != merge {
		t.Errorf("local feature moved to %s, want it left at %s", got, merge)
	}
	if parents := strings.Fields(h.git("rev-list", "--parents", "-n", "1", merge)); len(parents) != 3 {
		t.Errorf("the merge commit lost a parent: %v", parents)
	}
}

// A branch behind its base whose own commit fast-forwards the remote. The gate's
// rebase step would produce a commit that does NOT fast-forward it, so pushing
// that would be a force-update nobody asked for. It must refuse, leave the
// remote and the local branch alone, and say how to proceed.
func TestE2E_GateNeverForcePushesARewriteOfItsOwn(t *testing.T) {
	h, remote := pushRepo(t)
	published := publishFeature(t, h)
	advanceMain(t, h)
	h.git("switch", "feature")
	h.write("f.txt", "two\n")
	h.git("commit", "--no-verify", "-am", "feature two")
	tip := h.git("rev-parse", "HEAD")

	out, code := h.gitTry("push", "origin", "feature")
	if code == 0 {
		t.Fatalf("a push the gate could only complete by force-updating the remote must not pass:\n%s", out)
	}
	if got := remoteRef(t, remote, "feature"); got != published {
		t.Fatalf("remote feature = %s, want it untouched at %s: the gate force-updated it:\n%s", got, published, out)
	}
	if got := h.git("rev-parse", "feature"); got != tip {
		t.Errorf("local feature moved to %s, want it left at the developer's %s", got, tip)
	}
	if st := h.git("status", "--porcelain", "--untracked-files=no"); st != "" {
		t.Errorf("the refused push left the worktree dirty:\n%s", st)
	}
	for _, want := range []string{tip[:12], "force", "git merge"} {
		if !strings.Contains(out, want) {
			t.Errorf("the refusal should mention %q:\n%s", want, out)
		}
	}
}

// The developer rewrites deliberately: rebase onto main locally, then
// `git push --force-with-lease`. Git ran the hook for a forced ref, which is the
// consent, and the commit already contains main, so the gate rewrites nothing
// and the developer's own commit is what lands.
func TestE2E_DeveloperForcedRewriteStillPushes(t *testing.T) {
	h, remote := pushRepo(t)
	publishFeature(t, h)
	advanceMain(t, h)
	h.git("switch", "feature")
	h.git("rebase", "main")
	rebased := h.git("rev-parse", "HEAD")

	out, _ := h.gitTry("push", "--force-with-lease", "origin", "feature")
	if got := remoteRef(t, remote, "feature"); got != rebased {
		t.Fatalf("remote feature = %s, want the developer's rebased %s:\n%s", got, rebased, out)
	}
	if strings.Contains(out, "error: failed to push") && !strings.Contains(out, "exit 3") {
		t.Errorf("a consented rewrite must not read as a failure:\n%s", out)
	}
}
