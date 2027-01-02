package git

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A shallow clone is not borrowed from: git copies what its branches and tags
// reach. A commit the clone holds some other way has to be checked out all the
// same, as a forge's runner holds a pull request's head.
func TestScratchCheckout_InAShallowClone(t *testing.T) {
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	origin := t.TempDir()
	git(origin, "init", "-q", "-b", "main")
	git(origin, "commit", "-q", "--no-verify", "--allow-empty", "-m", "one")
	git(origin, "commit", "-q", "--no-verify", "--allow-empty", "-m", "two")
	git(origin, "checkout", "-q", "-b", "feature")
	git(origin, "commit", "-q", "--no-verify", "--allow-empty", "-m", "head")
	head := git(origin, "rev-parse", "HEAD")
	git(origin, "checkout", "-q", "main")

	clone := filepath.Join(t.TempDir(), "clone")
	git(origin, "clone", "-q", "--depth=2", "--no-single-branch", "file://"+filepath.ToSlash(origin), clone)
	r, err := Open(clone)
	if err != nil {
		t.Fatal(err)
	}
	checkout := func(held string) {
		t.Helper()
		dir, remove, err := r.ScratchCheckout(head)
		if err != nil {
			t.Fatalf("a head held by %s: %v", held, err)
		}
		defer remove()
		if got := git(dir, "rev-parse", "HEAD"); got != head {
			t.Errorf("a head held by %s: checked out %s", held, got)
		}
	}
	checkout("a remote-tracking ref")
	git(clone, "update-ref", "-d", "refs/remotes/origin/feature")
	checkout("no ref")
}
