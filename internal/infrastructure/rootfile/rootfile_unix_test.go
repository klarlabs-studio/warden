//go:build unix

package rootfile

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestReplaceAndRead(t *testing.T) {
	at := t.TempDir()
	for _, want := range []string{"one", "two, longer", "3"} {
		if err := Replace(at, "warden", "x.json", []byte(want)); err != nil {
			t.Fatal(err)
		}
		if got, err := Read(at, "warden", "x.json", 100); err != nil || string(got) != want {
			t.Errorf("%q, %v; want %q", got, err, want)
		}
	}
	if _, err := Read(at, "warden", "x.json", 0); err == nil || !strings.Contains(err.Error(), "more than 0 bytes") {
		t.Errorf("a file over the limit: %v", err)
	}
	if left, err := os.ReadDir(filepath.Join(at, "warden")); err != nil || len(left) != 1 {
		t.Errorf("left behind: %v, %v", left, err)
	}
}

// Gates of several worktrees can end at the same moment.
func TestReplace_ManyAtOnce(t *testing.T) {
	at := t.TempDir()
	var writers sync.WaitGroup
	for i := range 20 {
		writers.Go(func() {
			if err := Replace(at, "warden", "x.json", []byte(strings.Repeat(string(rune('a'+i)), 1000))); err != nil {
				t.Errorf("writer %d: %v", i, err)
			}
		})
	}
	writers.Wait()
	got, err := Read(at, "warden", "x.json", 2000)
	if err != nil || len(got) != 1000 || strings.Trim(string(got), string(got[:1])) != "" {
		t.Errorf("not one writer's file: %q, %v", got, err)
	}
	if left, err := os.ReadDir(filepath.Join(at, "warden")); err != nil || len(left) != 1 {
		t.Errorf("left behind: %v, %v", left, err)
	}
}

// What a killed writer left goes after a day; a file still being written stays.
func TestReplace_SweepsOldLeftovers(t *testing.T) {
	at := t.TempDir()
	dir := filepath.Join(at, "warden")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, age := range map[string]time.Duration{
		"x.json.0a.new": 25 * time.Hour, "x.json.0b.new": time.Hour, "other.json.0a.new": 25 * time.Hour, "x.json.bak": 25 * time.Hour,
	} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, time.Time{}, time.Now().Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	if err := Replace(at, "warden", "x.json", []byte("x")); err != nil {
		t.Fatal(err)
	}
	left, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range left {
		names = append(names, e.Name())
	}
	if got, want := strings.Join(names, " "), "other.json.0a.new x.json x.json.0b.new x.json.bak"; got != want {
		t.Errorf("left %q, want %q", got, want)
	}
}

// A gate's step can put anything at these paths. Nothing outside the git
// directory is read or written through it, and nothing is waited for.
func TestTakesNoLinkAndNoPipe(t *testing.T) {
	for name, prepare := range map[string]func(at, outside string) error{
		"the directory is a link": func(at, outside string) error {
			return os.Symlink(outside, filepath.Join(at, "warden"))
		},
		"the file is a link": func(at, outside string) error {
			if err := os.Mkdir(filepath.Join(at, "warden"), 0o700); err != nil {
				return err
			}
			return os.Symlink(filepath.Join(outside, "x.json"), filepath.Join(at, "warden", "x.json"))
		},
		"the file is a pipe": func(at, _ string) error {
			if err := os.Mkdir(filepath.Join(at, "warden"), 0o700); err != nil {
				return err
			}
			return syscall.Mkfifo(filepath.Join(at, "warden", "x.json"), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			at, outside := t.TempDir(), t.TempDir()
			theirs := filepath.Join(outside, "x.json")
			if err := os.WriteFile(theirs, []byte("theirs"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := prepare(at, outside); err != nil {
				t.Fatal(err)
			}
			if got, err := Read(at, "warden", "x.json", 100); err == nil {
				t.Errorf("read %q", got)
			}
			_ = Replace(at, "warden", "x.json", []byte("mine")) // a link or pipe in the file's place may be replaced
			if got, err := os.ReadFile(theirs); err != nil || string(got) != "theirs" {
				t.Errorf("the file outside is now %q (%v)", got, err)
			}
			if left, err := os.ReadDir(outside); err != nil || len(left) != 1 {
				t.Errorf("outside: %v, %v", left, err)
			}
		})
	}
}
