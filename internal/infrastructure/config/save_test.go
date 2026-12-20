package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// #473 review (M2): a replacement that fails at the rename leaves no temp
// file behind, and the existing config as it was.
func TestSave_ARenameFailureLeavesNoTempFileAndTheConfigAsItWas(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	original := []byte("# kept\nrules: []\n")
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatal(err)
	}
	failed := errors.New("rename refused")
	rename = func(string, string) error { return failed }
	t.Cleanup(func() { rename = os.Rename })

	err := NewRepository(dir).Save(domain.Config{Commands: map[string]string{"lint": "true"}})
	if !errors.Is(err, failed) {
		t.Fatalf("Save = %v, want the rename failure", err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, FileName+".*")); len(left) != 0 {
		t.Errorf("a failed rename left temp files: %v", left)
	}
	if got, _ := os.ReadFile(path); string(got) != string(original) {
		t.Errorf("the config changed:\n%s", got)
	}
}

// #473 review (M3): a new config is 0644; a replaced one keeps its own
// permission bits, so a config its owner made 0600 is not widened to 0644.
func TestSave_FileMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no POSIX permission bits")
	}
	cfg := domain.Config{Commands: map[string]string{"lint": "true"}}
	mode := func(t *testing.T, path string) os.FileMode {
		t.Helper()
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode().Perm()
	}

	t.Run("new", func(t *testing.T) {
		dir := t.TempDir()
		if err := NewRepository(dir).Save(cfg); err != nil {
			t.Fatal(err)
		}
		if got := mode(t, filepath.Join(dir, FileName)); got != 0o644 {
			t.Errorf("a new config is %v, want 0644", got)
		}
	})
	for _, keep := range []os.FileMode{0o600, 0o640, 0o644} {
		t.Run("replaced "+keep.String(), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, FileName)
			if err := os.WriteFile(path, []byte("rules: []\n"), keep); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, keep); err != nil { // past the umask
				t.Fatal(err)
			}
			if err := NewRepository(dir).Save(cfg); err != nil {
				t.Fatal(err)
			}
			if got := mode(t, path); got != keep {
				t.Errorf("replacing a %v config left it %v", keep, got)
			}
		})
	}
}
