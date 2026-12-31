package scanner

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// The installed version is what the scanner answers, not one a warning on
// stderr happens to name (#607). A scanner that answers on stderr only is
// still read there.
func TestLocalVersionReadsStdout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake scanner is a POSIX shell script")
	}
	for name, c := range map[string]struct{ script, want string }{
		"a warning names another version": {"echo 'warning: nox 9.9.9 is available' >&2\necho 'nox 1.15.0'", "1.15.0"},
		"the answer has no version":       {"echo 'warning: nox 9.9.9 is available' >&2\necho 'nox dev'", ""},
		"the answer is on stderr only":    {"echo 'nox 1.15.0' >&2", "1.15.0"},
	} {
		t.Run(name, func(t *testing.T) {
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "fakescanner"), []byte("#!/bin/sh\n"+c.script+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			if got := LocalVersion(context.Background(), t.TempDir(), "fakescanner"); got != c.want {
				t.Errorf("LocalVersion = %q, want %q", got, c.want)
			}
		})
	}
}
