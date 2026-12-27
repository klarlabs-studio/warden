package runhistory

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/filelock"
)

func entry(run string) *domain.HistoryEntry {
	return &domain.HistoryEntry{Schema: domain.HistorySchema, Run: run, At: time.Unix(1_800_000_000, 0).UTC(), Hook: domain.PrePush, Result: domain.HistoryPass}
}

func add(t *testing.T, gitDir, run string) {
	t.Helper()
	if err := Append(gitDir, entry(run)); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, gitDir string) ([]domain.HistoryEntry, int) {
	t.Helper()
	entries, unread, err := Read(gitDir)
	if err != nil {
		t.Fatal(err)
	}
	return entries, unread
}

// put writes the history file by hand.
func put(t *testing.T, gitDir, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(gitDir, dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Path(gitDir), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAppend_ManyWritersLoseNothing(t *testing.T) {
	gitDir := t.TempDir()
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			if err := Append(gitDir, entry(strconv.Itoa(i))); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	seen := map[string]bool{}
	entries, unread := read(t, gitDir)
	for i := range entries {
		seen[entries[i].Run] = true
	}
	if len(seen) != 40 || unread != 0 {
		t.Errorf("%d different runs, %d unread; want 40 and 0", len(seen), unread)
	}
}

func TestAppend_KeepsTheNewestWithinTheBound(t *testing.T) {
	gitDir := t.TempDir()
	line := `{"schema":"warden.history/v1","run":"old","at":"2026-12-01T00:00:00Z","hook":"pre_push","result":"pass","wall_ms":1}` + "\n"
	put(t, gitDir, strings.Repeat(line, maxBytes/len(line)))
	add(t, gitDir, "new")
	fi, err := os.Stat(Path(gitDir))
	if err != nil || fi.Size() > keepBytes || fi.Size() < keepBytes/2 || fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("size %d, mode %v, %v", fi.Size(), fi.Mode(), err)
	}
	entries, unread := read(t, gitDir)
	if unread != 0 || entries[len(entries)-1].Run != "new" {
		t.Errorf("%d unread, last run %q", unread, entries[len(entries)-1].Run)
	}
	if left, _ := filepath.Glob(filepath.Join(gitDir, dir, "*.new")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// Another process holds the lock and never lets go.
func TestAppend_WithoutTheLock(t *testing.T) {
	gitDir := t.TempDir()
	add(t, gitDir, "first")
	f, err := os.OpenFile(filepath.Join(gitDir, lockFile), os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if ok, err := filelock.TryExclusive(f); !ok || err != nil {
		t.Fatalf("lock: %v %v", ok, err)
	}
	filler := strings.Repeat("\n", maxBytes+1)
	put(t, gitDir, filler)
	start := time.Now()
	add(t, gitDir, "second")
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("waited %v for the lock", took)
	}
	if fi, err := os.Stat(Path(gitDir)); err != nil || fi.Size() <= maxBytes {
		t.Errorf("shortened without the lock: %v", err)
	}
	// Even then it does not grow without end.
	put(t, gitDir, strings.Repeat("\n", refuseBytes+1))
	if err := Append(gitDir, entry("third")); err == nil {
		t.Error("a file nobody can shorten grew on")
	}
}

func TestRead_SkipsWhatItDoesNotUnderstand(t *testing.T) {
	gitDir := t.TempDir()
	put(t, gitDir, "not json\n"+`{"schema":"warden.history/v9","at":"2026-12-01T00:00:00Z"}`+"\n"+`{"schema":"warden.history/v1","run":"half`)
	add(t, gitDir, "whole")
	entries, unread := read(t, gitDir)
	if len(entries) != 1 || entries[0].Run != "whole" || unread != 3 {
		t.Errorf("%d entries, %d unread; the line after half a line must survive", len(entries), unread)
	}
}

// A step can put anything in the way: nothing outside is read, written or
// removed.
func TestAppend_RefusesLinks(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, plant := range map[string]func(gitDir string) error{
		"the file": func(gitDir string) error {
			if err := os.Mkdir(filepath.Join(gitDir, dir), 0o700); err != nil {
				return err
			}
			return os.Symlink(outside, Path(gitDir))
		},
		"the directory": func(gitDir string) error { return os.Symlink(filepath.Dir(outside), filepath.Join(gitDir, dir)) },
	} {
		t.Run(name, func(t *testing.T) {
			gitDir := t.TempDir()
			if err := plant(gitDir); err != nil {
				t.Skip(err)
			}
			if err := Append(gitDir, entry("x")); err == nil {
				t.Error("followed a link")
			}
			if _, _, err := Read(gitDir); err == nil {
				t.Error("read through a link")
			}
			_, _ = Clean(gitDir)
			if data, err := os.ReadFile(outside); err != nil || string(data) != "untouched" {
				t.Errorf("the target is now %q, %v", data, err)
			}
			if left, _ := filepath.Glob(filepath.Join(filepath.Dir(outside), "history*")); len(left) != 0 {
				t.Errorf("written outside: %v", left)
			}
		})
	}
}

func TestClean(t *testing.T) {
	gitDir := t.TempDir()
	if removed, err := Clean(gitDir); removed || err != nil {
		t.Errorf("nothing to remove: %v %v", removed, err)
	}
	add(t, gitDir, "x")
	if removed, err := Clean(gitDir); !removed || err != nil {
		t.Errorf("remove: %v %v", removed, err)
	}
	if entries, _ := read(t, gitDir); len(entries) != 0 {
		t.Error("still there")
	}
}

// Warden up to 0.57 kept a file per worktree. Its lines still count, and the
// clone's history goes as a whole.
func TestClone_ReadsAndCleansTheOldFilesToo(t *testing.T) {
	common, outside := t.TempDir(), t.TempDir()
	one, two := filepath.Join(common, "worktrees", "one"), filepath.Join(common, "worktrees", "two")
	for _, dir := range []string{one, two} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	add(t, common, "main")
	add(t, one, "old-one")
	put(t, two, "not a line\n")
	add(t, outside, "elsewhere")
	if err := os.Symlink(outside, filepath.Join(common, "worktrees", "link")); err != nil {
		t.Skip(err)
	}
	entries, unread, err := ReadClone(common)
	if err != nil {
		t.Fatal(err)
	}
	var runs []string
	for _, e := range entries {
		runs = append(runs, e.Run)
	}
	if got := strings.Join(runs, " "); got != "main old-one" || unread != 1 {
		t.Errorf("runs %q, %d unread", got, unread)
	}
	if removed, err := CleanClone(common); !removed || err != nil {
		t.Errorf("clean: %v %v", removed, err)
	}
	if entries, unread, _ := ReadClone(common); len(entries) != 0 || unread != 0 {
		t.Errorf("left: %v, %d", entries, unread)
	}
	if entries, _ := read(t, outside); len(entries) != 1 {
		t.Error("a history outside the clone was removed")
	}
}

// A list of worktrees that cannot be read is not a clone without worktrees.
func TestClone_SaysWhenTheListCannotBeRead(t *testing.T) {
	common, elsewhere := t.TempDir(), t.TempDir()
	add(t, common, "main")
	old := filepath.Join(elsewhere, "one")
	if err := os.Mkdir(old, 0o700); err != nil {
		t.Fatal(err)
	}
	add(t, old, "elsewhere")
	if err := os.Symlink(elsewhere, filepath.Join(common, "worktrees")); err != nil {
		t.Skip(err)
	}
	if entries, _, err := ReadClone(common); err == nil || len(entries) != 1 {
		t.Errorf("read %v, %v; want the clone's own line and an error", entries, err)
	}
	if removed, err := CleanClone(common); !removed || err == nil {
		t.Errorf("clean: %v, %v", removed, err)
	}
	if entries, _ := read(t, old); len(entries) != 1 {
		t.Error("a history behind the link was removed")
	}
}

// One worktree's git dir that cannot be opened costs its own old lines only.
func TestClone_ReadsOnBesideADirThatCannotBeOpened(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory this user cannot open")
	}
	common := t.TempDir()
	closed := filepath.Join(common, "worktrees", "closed")
	if err := os.MkdirAll(closed, 0o700); err != nil {
		t.Fatal(err)
	}
	add(t, common, "main")
	if err := os.Chmod(closed, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
	if entries, unread, err := ReadClone(common); err != nil || len(entries) != 1 || unread != 1 {
		t.Errorf("%d entries, %d unread, %v; want the clone's own line, and one unread", len(entries), unread, err)
	}
	if _, err := CleanClone(common); err == nil {
		t.Error("clean has to say what it could not reach")
	}
}
