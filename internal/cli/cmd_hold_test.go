package cli

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// #542: `warden hold --ready FILE` is the helper a gate prefix runs. It
// writes FILE (new, private) once it runs, and holds until its stdin closes.
func TestHold_WritesTheReadyFileThenHoldsUntilStdinCloses(t *testing.T) {
	file := filepath.Join(t.TempDir(), "ready")
	r, w := io.Pipe()
	done := make(chan int, 1)
	var stderr bytes.Buffer
	go func() { done <- cmdHold([]string{"--ready", file}, r, &stderr) }()

	// The write end is still open: hold must be holding. It wrote the file
	// before it began to read, so one byte written now is read by it.
	if _, err := w.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(file)
	if err != nil {
		t.Fatalf("no ready file while holding: %v", err)
	}
	if !fi.Mode().IsRegular() || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Errorf("ready file mode %v, want a regular 0600 file", fi.Mode())
	}
	select {
	case code := <-done:
		t.Fatalf("hold returned %d while its stdin was open", code)
	default:
	}
	_ = w.Close()
	if code := <-done; code != 0 {
		t.Errorf("exit %d after stdin closed, want 0 (%s)", code, stderr.String())
	}
}

// Anything already at FILE (a symlink, a stranger's file) is never written
// over or through: hold fails, so the prefix fails and the gate runs without
// it.
func TestHold_RefusesAnExistingPath(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "ready")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("no symlinks here")
	}
	var stderr bytes.Buffer
	if code := cmdHold([]string{"--ready", link}, bytes.NewReader(nil), &stderr); code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Errorf("hold wrote through a symlink: %q", b)
	}
}

func TestHold_Usage(t *testing.T) {
	for _, args := range [][]string{nil, {"--ready"}, {"--ready", "a", "b"}, {"--other", "a"}} {
		if code := cmdHold(args, bytes.NewReader(nil), io.Discard); code != 2 {
			t.Errorf("hold %q: exit %d, want 2", args, code)
		}
	}
}
