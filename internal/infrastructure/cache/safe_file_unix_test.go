//go:build unix

package cache

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// #533 review, point 8: a pass that is a link to a valid pass, or a named
// pipe, is a miss, and looking it up does not block. A store directory that
// is a link is not written through.
func TestGatePasses_OnlyARegularFileIsRead(t *testing.T) {
	now := time.Now().UTC()
	signer := newTestSigner(t)
	q, pass := gatePassFixture(now)

	real := t.TempDir()
	if err := OpenGatePasses(real, "v1", signer).Save(pass); err != nil {
		t.Fatal(err)
	}
	src := OpenGatePasses(real, "v1", signer).path(q.Branch, q.Remote)

	linked := OpenGatePasses(t.TempDir(), "v1", signer)
	if err := os.MkdirAll(linked.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(src, linked.path(q.Branch, q.Remote)); err != nil {
		t.Fatal(err)
	}
	if _, ok := linked.Lookup(q, now); ok {
		t.Error("a pass reached through a symbolic link must not be found")
	}

	piped := OpenGatePasses(t.TempDir(), "v1", signer)
	if err := os.MkdirAll(piped.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(piped.path(q.Branch, q.Remote), 0o600); err != nil {
		t.Skip("mkfifo:", err)
	}
	done := make(chan bool, 1)
	go func() { _, ok := piped.Lookup(q, now); done <- ok }()
	select {
	case ok := <-done:
		if ok {
			t.Error("a named pipe must not be read as a pass")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("looking up a named pipe blocked")
	}

	gitDir := t.TempDir()
	elsewhere := t.TempDir()
	if err := os.MkdirAll(filepath.Join(gitDir, "warden"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(gitDir, "warden", "gate-passes")); err != nil {
		t.Fatal(err)
	}
	if err := OpenGatePasses(gitDir, "v1", signer).Save(pass); err == nil {
		t.Error("a store directory that is a link must not be written through")
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Errorf("wrote through the link: %v", entries)
	}
}

// #533 review: a linked .git/warden is refused before anything is created
// inside it.
func TestGatePasses_ALinkedWardenDirIsNotWrittenThrough(t *testing.T) {
	gitDir := t.TempDir()
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(gitDir, "warden")); err != nil {
		t.Fatal(err)
	}
	_, pass := gatePassFixture(time.Now().UTC())
	if err := OpenGatePasses(gitDir, "v1", newTestSigner(t)).Save(pass); err == nil {
		t.Error("a linked .git/warden must not be written through")
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Errorf("created %v inside the link's target", entries)
	}
}
