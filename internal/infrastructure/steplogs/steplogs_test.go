package steplogs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/application"
)

const runID = "run_20261223T190000.000000000"

// outside is a directory beyond the git dir that a planted link points at;
// nothing may be written to it, removed from it, or changed in it.
func outside(t *testing.T) (string, func()) {
	t.Helper()
	dir := t.TempDir()
	keep := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(keep, []byte("untouched"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(dir)
	return dir, func() {
		t.Helper()
		entries, _ := os.ReadDir(dir)
		if len(entries) != 1 {
			t.Errorf("the outside directory changed: %d entries", len(entries))
		}
		if b, err := os.ReadFile(keep); err != nil || string(b) != "untouched" {
			t.Errorf("the outside file changed: %q, %v", b, err)
		}
		if now, _ := os.Stat(dir); now.Mode() != fi.Mode() {
			t.Errorf("the outside directory's mode changed: %v → %v", fi.Mode(), now.Mode())
		}
	}
}

func mkdirs(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

func TestKeep_WritesAnOwnerOnlyLogUnderTheRun(t *testing.T) {
	git := t.TempDir()
	sink := mustRun(t, git)
	path, err := sink.Keep("test", []byte("FAIL: TestX\n"))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(git, "warden", "step-logs", runID, "test.log"); path != want {
		t.Errorf("path = %q, want %q", path, want)
	}
	if b, _ := os.ReadFile(path); string(b) != "FAIL: TestX\n" {
		t.Errorf("log = %q", b)
	}
	for p, want := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700, filepath.Join(git, "warden", "step-logs"): 0o700} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: mode %v, want %v (%v)", p, fi.Mode().Perm(), want, err)
		}
	}
	// A second failed step of the same run writes beside it.
	if _, err := sink.Keep("lint", []byte("x")); err != nil {
		t.Errorf("a second step's log: %v", err)
	}
}

// A gate step can write to .git/warden: whatever it plants there, the log
// goes nowhere but under the git dir, and a refusal is said once.
func TestKeep_RefusesWhatAStepCouldPlant(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks and named pipes")
	}
	t.Run("a symlinked step-logs directory", func(t *testing.T) {
		git := t.TempDir()
		out, check := outside(t)
		mkdirs(t, filepath.Join(git, "warden"))
		if err := os.Symlink(out, filepath.Join(git, "warden", "step-logs")); err != nil {
			t.Fatal(err)
		}
		if _, err := (Store{}).ForRun(git, runID); err == nil {
			t.Fatal("set up through a symlinked step-logs directory")
		}
		check()
	})
	t.Run("a step-logs directory linked elsewhere inside the git dir", func(t *testing.T) {
		// os.Root keeps everything inside the git dir; a link that stays
		// inside it (into refs, hooks, objects) is refused on its own.
		git := t.TempDir()
		refs := filepath.Join(git, "refs")
		mkdirs(t, refs, filepath.Join(git, "warden"))
		if err := os.Symlink(refs, filepath.Join(git, "warden", "step-logs")); err != nil {
			t.Fatal(err)
		}
		if _, err := (Store{}).ForRun(git, runID); err == nil {
			t.Fatal("set up through a link into refs")
		}
		if entries, _ := os.ReadDir(refs); len(entries) != 0 {
			t.Errorf("refs changed: %d entries", len(entries))
		}
		if _, err := Clean(git); err == nil {
			t.Error("cleaned through a link into refs")
		}
	})
	t.Run("a symlinked warden directory", func(t *testing.T) {
		git := t.TempDir()
		out, check := outside(t)
		if err := os.Symlink(out, filepath.Join(git, "warden")); err != nil {
			t.Fatal(err)
		}
		if _, err := (Store{}).ForRun(git, runID); err == nil {
			t.Fatal("set up through a symlinked warden directory")
		}
		check()
	})
	t.Run("a run directory that already exists", func(t *testing.T) {
		git := t.TempDir()
		mkdirs(t, filepath.Join(git, "warden", "step-logs", runID))
		if _, err := (Store{}).ForRun(git, runID); err == nil {
			t.Fatal("used a run directory it did not create")
		}
	})
	t.Run("a symlinked log file planted during the run", func(t *testing.T) {
		git := t.TempDir()
		out, check := outside(t)
		sink := mustRun(t, git)
		if err := os.Symlink(filepath.Join(out, "keep.txt"), filepath.Join(git, "warden", "step-logs", runID, "test.log")); err != nil {
			t.Fatal(err)
		}
		if _, err := sink.Keep("test", []byte("secret")); err == nil {
			t.Fatal("wrote through a planted symlink")
		}
		check()
	})
}

// Pruning goes through the root too: only directories named like a run id,
// never a link, never anything outside.
func TestKeep_PrunesOnlyOldRunDirectories(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	git := t.TempDir()
	logs := filepath.Join(git, "warden", "step-logs")
	out, check := outside(t)
	base := time.Now().Add(-time.Hour)
	var oldest string
	for i := 0; i < keptRuns+5; i++ {
		name := fmt.Sprintf("run_20261101T%06d.000000000", i)
		if i == 0 {
			oldest = name
		}
		mkdirs(t, filepath.Join(logs, name))
		mod := base.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(filepath.Join(logs, name), mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	// A link named like the oldest run, and a directory not named like one.
	link := "run_20261001T000000.000000000"
	if err := os.Symlink(out, filepath.Join(logs, link)); err != nil {
		t.Fatal(err)
	}
	mkdirs(t, filepath.Join(logs, "notes-of-mine"))
	old := base.Add(-24 * time.Hour)
	_ = os.Chtimes(filepath.Join(logs, "notes-of-mine"), old, old)

	if _, err := mustRun(t, git).Keep("test", []byte("out")); err != nil {
		t.Fatal(err)
	}
	var runs int
	entries, _ := os.ReadDir(logs)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "run_2026") && e.Type().IsDir() {
			runs++
		}
	}
	if runs != keptRuns {
		t.Errorf("%d run directories kept, want %d", runs, keptRuns)
	}
	if _, err := os.Stat(filepath.Join(logs, oldest)); !os.IsNotExist(err) {
		t.Errorf("the oldest run survived: %v", err)
	}
	for _, name := range []string{link, "notes-of-mine", runID} {
		if _, err := os.Lstat(filepath.Join(logs, name)); err != nil {
			t.Errorf("%s was removed: %v", name, err)
		}
	}
	check()
}

func TestClean(t *testing.T) {
	git := t.TempDir()
	sink := mustRun(t, git)
	if _, err := sink.Keep("test", []byte("out")); err != nil {
		t.Fatal(err)
	}
	_ = sink.Close()
	removed, err := Clean(git)
	if err != nil || !removed {
		t.Fatalf("removed %t, err %v", removed, err)
	}
	if _, err := os.Stat(filepath.Join(git, "warden", "step-logs")); !os.IsNotExist(err) {
		t.Errorf("logs survived: %v", err)
	}
	if removed, err := Clean(git); err != nil || removed {
		t.Errorf("nothing left: removed %t, err %v", removed, err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	out, check := outside(t)
	if err := os.Symlink(out, filepath.Join(git, "warden", "step-logs")); err != nil {
		t.Fatal(err)
	}
	if _, err := Clean(git); err == nil {
		t.Error("cleaned through a symlinked step-logs directory")
	}
	check()
}

func mustRun(t *testing.T, git string) application.FailureLogSink {
	t.Helper()
	sink, err := Store{}.ForRun(git, runID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sink.Close() })
	return sink
}

// #531 b1: the run's directory is made before any step runs, and the logs
// are written through a root on it, so swapping the git dir's step-logs or
// the run directory afterwards changes nothing.
func TestForRun_SetsUpBeforeTheStepsAndHoldsTheRunDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	git := t.TempDir()
	sink := mustRun(t, git)
	runDir := filepath.Join(git, "warden", "step-logs", runID)
	if fi, err := os.Stat(runDir); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("run directory not made before a step: %v", err)
	}
	// A step swaps the run directory for a link to somewhere else.
	out, check := outside(t)
	moved := filepath.Join(t.TempDir(), "moved")
	if err := os.Rename(runDir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(out, runDir); err != nil {
		t.Fatal(err)
	}
	if _, err := sink.Keep("test", []byte("secret")); err != nil {
		t.Fatal(err)
	}
	check()
	if b, err := os.ReadFile(filepath.Join(moved, "test.log")); err != nil || string(b) != "secret" {
		t.Errorf("the log did not go to the directory the run made: %q, %v", b, err)
	}
}

// #531 b1: a run that kept no log leaves nothing behind; one that did keeps it.
func TestClose_RemovesAnEmptyRunDirectory(t *testing.T) {
	git := t.TempDir()
	runDir := filepath.Join(git, "warden", "step-logs", runID)
	sink, err := Store{}.ForRun(git, runID)
	if err != nil {
		t.Fatal(err)
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(runDir); !os.IsNotExist(err) {
		t.Errorf("a passing run left its directory: %v", err)
	}
	sink, err = Store{}.ForRun(git, runID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sink.Keep("test", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(runDir, "test.log")); err != nil {
		t.Errorf("a kept log was removed at close: %v", err)
	}
	if _, err := sink.Keep("lint", []byte("x")); err == nil {
		t.Error("a closed sink still writes")
	}
}

// #531 b3: a log whose write fails is removed, not left half written.
func TestKeep_RemovesAPartialLog(t *testing.T) {
	git := t.TempDir()
	sink := mustRun(t, git)
	orig := writeLog
	writeLog = func(f *os.File, b []byte) error {
		_, _ = f.Write(b[:2])
		return errors.New("disk full")
	}
	t.Cleanup(func() { writeLog = orig })
	if _, err := sink.Keep("test", []byte("secret")); err == nil {
		t.Fatal("a failed write reported a log")
	}
	if _, err := os.Lstat(filepath.Join(git, "warden", "step-logs", runID, "test.log")); !os.IsNotExist(err) {
		t.Errorf("the partial log was left: %v", err)
	}
}
