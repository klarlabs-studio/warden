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
	if e, ok := before["README.md"]; !ok || !e.Tracked {
		t.Fatalf("the dirty tracked file is not in the snapshot: %+v", before)
	}
	if e, ok := before[".gitignore"]; !ok || e.Tracked {
		t.Fatalf("the untracked .gitignore is not listed as untracked: %+v", before)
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
	tracked, untracked := before.Changes(after)
	if !slices.Equal(tracked, []string{"README.md"}) {
		t.Errorf("tracked = %v, want the second write to README.md", tracked)
	}
	if !slices.Equal(untracked, []string{"state.txt"}) {
		t.Errorf("untracked = %v, want state.txt and not the ignored cache/out.bin", untracked)
	}
}
