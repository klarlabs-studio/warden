package service

import (
	"os"
	"path/filepath"
	"testing"
)

// In a submodule git lists the main worktree by its git directory, so its folder
// has to come from elsewhere, also when warden runs in a linked worktree.
func TestCloneDirs_OfASubmodule(t *testing.T) {
	t.Setenv("WARDEN_CONFIG_DIR", t.TempDir())
	source, super, linked := initRepo(t), initRepo(t), filepath.Join(t.TempDir(), "linked")
	gitIn(t, source, "commit", "-q", "--allow-empty", "--no-verify", "-m", "a")
	gitIn(t, super, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", source, "sub")
	sub := filepath.Join(super, "sub")
	gitIn(t, sub, "worktree", "add", "-q", "--detach", linked)
	for _, in := range []string{sub, linked} {
		svc, err := New(in, "test", autoApprover{})
		if err != nil {
			t.Fatal(err)
		}
		dirs, err := svc.cloneDirs()
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{sub, linked} {
			if !holds(t, dirs, want) {
				t.Errorf("from %s: %v lacks %s", in, dirs, want)
			}
		}
	}
}

func holds(t *testing.T, dirs []string, want string) bool {
	t.Helper()
	is, err := os.Stat(want)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		if fi, err := os.Stat(dir); err == nil && os.SameFile(fi, is) {
			return true
		}
	}
	return false
}

// With a separate git directory git does not record where the main checkout is.
// Seen from a linked worktree it is unknown, and so is what may be run.
func TestCloneDirs_UnknownMainCheckout(t *testing.T) {
	t.Setenv("WARDEN_CONFIG_DIR", t.TempDir())
	root := t.TempDir()
	main, linked, bare := filepath.Join(root, "main"), filepath.Join(root, "linked"), filepath.Join(root, "of-bare")
	gitIn(t, root, "init", "-q", "--separate-git-dir", filepath.Join(root, "elsewhere.git"), main)
	gitIn(t, main, "-c", "user.name=t", "-c", "user.email=t", "commit", "-q", "--allow-empty", "--no-verify", "-m", "a")
	gitIn(t, main, "worktree", "add", "-q", "--detach", linked)
	gitIn(t, root, "clone", "-q", "--bare", main, "bare.git")
	gitIn(t, filepath.Join(root, "bare.git"), "worktree", "add", "-q", "--detach", bare)
	for in, known := range map[string]bool{main: true, linked: false, bare: true} {
		svc, err := New(in, "test", autoApprover{})
		if err != nil {
			t.Fatal(err)
		}
		dirs, err := svc.cloneDirs()
		if (err == nil) != known || known && !holds(t, dirs, in) {
			t.Errorf("from %s: %v, %v; want it known: %v", in, dirs, err, known)
		}
	}
}
