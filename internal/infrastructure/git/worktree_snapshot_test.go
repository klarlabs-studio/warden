package git

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// A snapshot sees a new untracked file, a tracked edit and a second write to
// a file that was already dirty; a file .gitignore covers is not counted (#535).
func TestWorktree_ChangeSnapshot(t *testing.T) {
	dir := newTestRepo(t)
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".gitignore", "cache/\n")
	write("README.md", "already dirty\n")
	w := &Worktree{Dir: dir}
	before, err := w.ChangeSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := before.Paths["README.md"]; !ok || !e.Tracked {
		t.Fatalf("the dirty tracked file is not in the snapshot: %+v", before)
	}
	if e, ok := before.Paths[".gitignore"]; !ok || e.Tracked {
		t.Fatalf("the untracked .gitignore is not listed as untracked: %+v", before)
	}
	if len(before.Head) != 40 {
		t.Fatalf("HEAD not recorded: %q", before.Head)
	}

	// Let the clock move so a rewrite of the same size has a new mtime.
	time.Sleep(20 * time.Millisecond)
	write("README.md", "dirty again\n")
	write("state.txt", "good\n")
	if err := os.MkdirAll(filepath.Join(dir, "cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	write("cache/out.bin", "ignored output\n")

	after, err := w.ChangeSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	d := before.Diff(after)
	if !slices.Equal(d.Tracked, []string{"README.md"}) {
		t.Errorf("tracked = %v, want the second write to README.md", d.Tracked)
	}
	if !slices.Equal(d.Untracked, []string{"state.txt"}) {
		t.Errorf("untracked = %v, want state.txt and not the ignored cache/out.bin", d.Untracked)
	}
	if d.HeadMoved {
		t.Error("HEAD reported as moved without a commit")
	}
}

// After `git rm --cached a.go` git lists the path twice, deleted from the
// index and untracked in the tree; the tracked entry must win (vee point 1).
func TestWorktree_ChangeSnapshotTrackedWinsForAPathListedTwice(t *testing.T) {
	dir := newTestRepo(t)
	w := &Worktree{Dir: dir}
	before, err := w.ChangeSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "rm", "-q", "--cached", "README.md")
	after, err := w.ChangeSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if e := after.Paths["README.md"]; !e.Tracked {
		t.Fatalf("README.md reads as untracked: %+v", after.Paths)
	}
	if d := before.Diff(after); !slices.Equal(d.Tracked, []string{"README.md"}) {
		t.Errorf("tracked = %v untracked = %v", d.Tracked, d.Untracked)
	}
}

// A parallel step that commits leaves no dirty path; HEAD tells (vee point 2).
func TestWorktree_ChangeSnapshotSeesACommit(t *testing.T) {
	dir := newTestRepo(t)
	w := &Worktree{Dir: dir}
	before, err := w.ChangeSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "a step committed")
	after, err := w.ChangeSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if d := before.Diff(after); !d.HeadMoved {
		t.Errorf("a commit was not seen: %+v", d)
	}
}
