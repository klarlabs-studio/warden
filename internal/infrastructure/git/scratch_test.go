package git

import (
	"os"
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

// A blobless clone has no files to lend. The command the check names fetches
// them, and then the checkout is there.
func TestScratchCheckout_InABloblessClone(t *testing.T) {
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	origin := t.TempDir()
	git(origin, "init", "-q", "-b", "main")
	git(origin, "config", "uploadpack.allowFilter", "true")
	git(origin, "config", "uploadpack.allowAnySHA1InWant", "true")
	if err := os.WriteFile(filepath.Join(origin, "f.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(origin, "add", "f.txt")
	git(origin, "commit", "-q", "--no-verify", "-m", "one")
	head := git(origin, "rev-parse", "HEAD")
	clone := filepath.Join(t.TempDir(), "clone")
	git(origin, "clone", "-q", "--filter=blob:none", "--no-checkout", "file://"+filepath.ToSlash(origin), clone)
	r, err := Open(clone)
	if err != nil {
		t.Fatal(err)
	}
	if _, remove, err := r.ScratchCheckout(head); err == nil {
		remove()
		t.Fatal("the fixture is wrong: without its files the checkout must fail")
	} else if !strings.Contains(err.Error(), "f.txt") || strings.Contains(err.Error(), "git archive") {
		t.Errorf("want what is missing, and no command: %v", err)
	}
	git(clone, "archive", "-o", os.DevNull, head)
	dir, remove, err := r.ScratchCheckout(head)
	if err != nil {
		t.Fatalf("after git archive: %v", err)
	}
	defer remove()
	if got, err := os.ReadFile(filepath.Join(dir, "f.txt")); err != nil || string(got) != "one\n" {
		t.Errorf("checked out %q, %v", got, err)
	}
}

// A checkout can have every file and still read as changed: two paths that
// differ only in case on a filesystem that cannot hold both, or CRLF files
// under text=auto. Nothing is missing, so it is a checkout.
func TestScratchCheckout_ADirtyButCompleteCheckout(t *testing.T) {
	dir := t.TempDir()
	git := func(stdin string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t"}, args...)...)
		cmd.Dir, cmd.Stdin = dir, strings.NewReader(stdin)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	git("", "init", "-q", "-b", "main")
	add := func(path, body string) {
		blob := git(body, "hash-object", "-w", "--stdin", "--no-filters")
		git("", "update-index", "--add", "--cacheinfo", "100644,"+blob+","+path)
	}
	add("name.txt", "lower\n")
	add("NAME.txt", "upper\n")
	add("crlf.txt", "a\r\nb\r\n")
	add(".gitattributes", "* text=auto\n")
	git("", "commit", "-q", "--no-verify", "-m", "one")
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, remove, err := r.ScratchCheckout(git("", "rev-parse", "HEAD"))
	if err != nil {
		t.Fatal(err)
	}
	remove()
}
