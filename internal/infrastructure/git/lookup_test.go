package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestCommitAtAndMainlineFork(t *testing.T) {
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
	if _, found, err := r.MainlineFork(root, other); err != nil || found {
		t.Fatalf("unrelated histories must be not-found: %v %v", found, err)
	}
	if f, found, err := r.MainlineFork(root, root); err != nil || !found || f != root {
		t.Fatalf("a commit on the line is its own fork: %q %v %v", f, found, err)
	}

	// line: root - b - m, where m merges x (root - p1 - x) as its second parent.
	run("checkout", "-q", "-b", "line", root)
	run("commit", "-q", "--allow-empty", "-m", "b")
	b, _, _ := r.CommitAt("HEAD")
	run("checkout", "-q", "-b", "pr", root)
	run("commit", "-q", "--allow-empty", "-m", "p1")
	p1, _, _ := r.CommitAt("HEAD")
	run("commit", "-q", "--allow-empty", "-m", "x")
	x, _, _ := r.CommitAt("HEAD")
	run("checkout", "-q", "line")
	run("merge", "-q", "--no-ff", "-m", "m", "pr")
	m, _, _ := r.CommitAt("HEAD")
	for _, tc := range []struct{ name, commit, want string }{
		{"the line's tip", m, m},
		{"a commit on the line", b, b},
		{"a merged commit is not on the line", x, root},
		{"nor is its first parent", p1, root},
	} {
		if f, found, err := r.MainlineFork(tc.commit, m); err != nil || !found || f != tc.want {
			t.Errorf("%s: fork = %q %v %v, want %q", tc.name, f, found, err, tc.want)
		}
	}
	run("checkout", "-q", "-b", "ahead", m)
	run("commit", "-q", "--allow-empty", "-m", "ahead")
	ahead, _, _ := r.CommitAt("HEAD")
	if f, found, err := r.MainlineFork(ahead, m); err != nil || !found || f != m {
		t.Errorf("a commit ahead of the line forks at its tip: %q %v %v", f, found, err)
	}

	// A broken repository is an error, never "not found".
	if err := os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.CommitAt("refs/remotes/origin/main"); err == nil {
		t.Fatal("git failing must surface as an error")
	}
}
