package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestCommitAtAndMergeBaseFound(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("init", "-q")
	run("config", "user.email", "warden-test")
	run("config", "user.name", "t")
	run("commit", "-q", "--allow-empty", "-m", "root")
	r := &Repo{Dir: dir}

	root, found, err := r.CommitAt("HEAD")
	if err != nil || !found || root == "" {
		t.Fatalf("HEAD: %q %v %v", root, found, err)
	}
	if _, found, err := r.CommitAt("refs/remotes/origin/main"); err != nil || found {
		t.Fatalf("a missing ref must be not-found, not an error: %v %v", found, err)
	}
	if _, found, err := r.CommitAt(root + "^1"); err != nil || found {
		t.Fatalf("a root's parent must be not-found: %v %v", found, err)
	}
	run("checkout", "-q", "--orphan", "other")
	run("commit", "-q", "--allow-empty", "-m", "orphan")
	other, _, _ := r.CommitAt("HEAD")
	if _, found, err := r.MergeBaseFound(root, other); err != nil || found {
		t.Fatalf("unrelated histories must be not-found: %v %v", found, err)
	}
	if mb, found, err := r.MergeBaseFound(root, root); err != nil || !found || mb != root {
		t.Fatalf("merge-base of a commit with itself: %q %v %v", mb, found, err)
	}

	// A broken repository is an error, never "not found".
	if err := os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.CommitAt("refs/remotes/origin/main"); err == nil {
		t.Fatal("git failing must surface as an error")
	}
}
