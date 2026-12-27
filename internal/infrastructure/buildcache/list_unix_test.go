//go:build unix

package buildcache

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/application"
)

// unknownWorktrees makes the list of linked worktrees unreadable in the ways
// that must not read as "there are none".
func unknownWorktrees() map[string]func(r *repo) {
	return map[string]func(r *repo){
		"no permission": func(r *repo) {
			if os.Geteuid() == 0 {
				r.t.Skip("root reads everything")
			}
			dir := filepath.Join(r.common, "worktrees")
			if err := os.Chmod(dir, 0); err != nil {
				r.t.Fatal(err)
			}
			r.t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		},
		"a link": func(r *repo) {
			dir := filepath.Join(r.common, "worktrees")
			if err := os.Rename(dir, dir+"-elsewhere"); err != nil {
				r.t.Fatal(err)
			}
			if err := os.Symlink(dir+"-elsewhere", dir); err != nil {
				r.t.Fatal(err)
			}
		},
	}
}

func TestList_SaysWhenItIsIncomplete(t *testing.T) {
	r := newRepo(t)
	main := r.used(application.BuildCacheDir(r.common), 4, time.Hour)
	if caches, err := List(main); err != nil || len(caches) != 1 {
		t.Errorf("without linked worktrees: %d caches, %v", len(caches), err)
	}
	for name, breakIt := range unknownWorktrees() {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t)
			main := r.used(application.BuildCacheDir(r.common), 4, time.Hour)
			r.used(r.worktree("a"), 4, time.Hour)
			breakIt(r)
			caches, err := List(main)
			if err == nil || len(caches) != 1 || caches[0].Dir != main {
				t.Errorf("listed %+v, %v; want the main checkout's and an error", caches, err)
			}
			if dirs, err := All(main); err == nil || len(dirs) != 1 {
				t.Errorf("all: %v, %v", dirs, err)
			}
		})
	}
}

// The automatic check removes nothing on a guess, and says nothing.
func TestTrim_UnknownWorktrees(t *testing.T) {
	for name, breakIt := range unknownWorktrees() {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t)
			main := r.used(application.BuildCacheDir(r.common), 9, time.Hour)
			r.used(r.worktree("a"), 9, time.Hour)
			breakIt(r)
			if err := r.trim(main, "1KiB"); err != nil {
				t.Fatal(err)
			}
			_ = os.Chmod(filepath.Join(r.common, "worktrees"), 0o700)
			r.wantKept(map[string]bool{main: true, filepath.Join(r.entry("a"), "warden", "build-cache"): true})
			if len(r.said) != 0 {
				t.Errorf("said %q", r.said)
			}
		})
	}
}

// git's entry of a worktree can hold a pipe or a link in place of a file.
func TestList_WaitsForNoPipeAndFollowsNoLink(t *testing.T) {
	for name, put := range map[string]func(path string) error{
		"a pipe": func(path string) error { return syscall.Mkfifo(path, 0o600) },
		"a link": func(path string) error {
			if err := os.WriteFile(path+"-elsewhere", []byte("/gone/.git\n"), 0o600); err != nil {
				return err
			}
			return os.Symlink(path+"-elsewhere", path)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t)
			dir := r.used(r.worktree("a"), 4, time.Hour)
			path := filepath.Join(r.entry("a"), "gitdir")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := put(path); err != nil {
				t.Fatal(err)
			}
			listed := make(chan []Cache, 1)
			go func() {
				caches, _ := List(application.BuildCacheDir(r.common))
				listed <- caches
			}()
			select {
			case caches := <-listed:
				if len(caches) != 1 || caches[0].Dir != dir || caches[0].Worktree != "" || caches[0].Gone {
					t.Errorf("listed %+v, want an unknown folder that is not gone", caches)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("it waits")
			}
		})
	}
}
