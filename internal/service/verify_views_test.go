package service

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// countViews puts a git in front of the real one that notes every verified
// view built, and returns how many there were since.
func countViews(t *testing.T) func() int {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the counting git is a shell script")
	}
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "views")
	script := "#!/bin/sh\ncase \"$*\" in *' init -q --bare '*) echo view >>'" + log + "';; esac\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() int {
		data, err := os.ReadFile(log)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return strings.Count(string(data), "view")
	}
}

// A view holds a copy of the history, so a verify builds one and asks it
// everything, however many of its checks walk.
func TestVerify_BuildsOneViewForAllItsWalks(t *testing.T) {
	f := newRecheckFixture(t, recheckConfig, nil)
	f.write(t, signAs(t, f.svc, f.note(t)))
	views := countViews(t)
	if res := f.verify(t, f.keys...); !res.Validated {
		t.Fatalf("the fixture's note must be a proof: %q", res.RecheckWhy)
	}
	if n := views(); n != 1 {
		t.Errorf("%d views built for one verify, want 1", n)
	}
}
