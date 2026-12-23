//go:build unix

package steplogs

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A named pipe planted where a later step's log goes fails the open at once:
// O_EXCL never opens an existing path, so nothing waits for a reader.
func TestKeep_ANamedPipeDoesNotBlock(t *testing.T) {
	git := t.TempDir()
	sink := mustRun(t, git)
	if err := syscall.Mkfifo(filepath.Join(git, "warden", "step-logs", runID, "test.log"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := sink.Keep("test", []byte("secret")); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("wrote into a named pipe")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("blocked on a named pipe")
	}
	_ = os.Remove(filepath.Join(git, "warden", "step-logs", runID, "test.log"))
}
