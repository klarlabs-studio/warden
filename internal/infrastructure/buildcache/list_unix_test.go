//go:build unix

package buildcache

import (
	"errors"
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

// A cache behind a folder that cannot be searched is not "no cache".
func TestList_SaysWhenACacheCannotBeReached(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	for locked, mode := range map[string]os.FileMode{"a/warden": 0, "a": 0, ".": 0o400} {
		r := newRepo(t)
		main := r.used(application.BuildCacheDir(r.common), 4, time.Hour)
		r.used(r.worktree("a"), 4, time.Hour)
		dir := filepath.Join(r.common, "worktrees", locked)
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		if caches, err := List(main); err == nil || len(caches) != 1 {
			t.Errorf("%s: listed %d caches, %v; want one and an error", locked, len(caches), err)
		}
	}
}

// The files beside a cache are warden's own, but a step can put a link in place
// of one. Nothing outside the git folder is made, changed or removed through it.
func TestCache_FollowsNoLinkBesideIt(t *testing.T) {
	for name, use := range map[string]func(dir string){
		"clean": func(dir string) { _, _ = Clean(dir) },
		"hold": func(dir string) {
			if held, _, _ := Hold(dir); held != nil {
				held.Release()
			}
		},
		"exclusive": func(dir string) { _, _ = Exclusive(dir, func() error { return nil }) },
		"trim":      func(dir string) { _ = Manager{Getenv: func(string) string { return "1KiB" }}.Trim(dir) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t)
			dir, outside := fill(t, application.BuildCacheDir(r.common), 4<<10), t.TempDir()
			for i, path := range []string{LockPath(dir), UsedPath(dir), CheckedPath(dir)} {
				if err := os.Symlink(filepath.Join(outside, string(rune('a'+i))), path); err != nil {
					t.Fatal(err)
				}
			}
			use(dir)
			if made, err := os.ReadDir(outside); err != nil || len(made) != 0 {
				t.Errorf("made outside: %v (%v)", made, err)
			}
		})
	}
}

// The folder with the cache can be a link too, to another repository's.
func TestClean_FollowsNoLinkedFolder(t *testing.T) {
	r, other := newRepo(t), newRepo(t)
	theirs := fill(t, application.BuildCacheDir(other.common), 4<<10)
	if err := os.MkdirAll(r.common, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(theirs), filepath.Join(r.common, "warden")); err != nil {
		t.Fatal(err)
	}
	if ev, err := Clean(application.BuildCacheDir(r.common)); err == nil || ev.Removed || ev.Size != 0 {
		t.Errorf("%+v, %v; want a refusal, and nothing measured", ev, err)
	}
	if caches, err := List(application.BuildCacheDir(r.common)); err == nil || len(caches) != 0 {
		t.Errorf("listed %+v, %v; want none and an error", caches, err)
	}
	if !exists(t, theirs) {
		t.Error("another repository's cache was removed")
	}
}

// Whatever becomes a link after the list was made, a removal stays in the git
// folder that the list was made for.
func TestAll_CleansOnlyInItsOwnRepository(t *testing.T) {
	for _, swapped := range []string{"worktrees", "worktrees/a", "worktrees/a/warden"} {
		r, outside := newRepo(t), t.TempDir()
		main := application.BuildCacheDir(r.common)
		r.used(r.worktree("a"), 4, time.Hour)
		listed, err := All(main)
		if err != nil || len(listed) != 1 {
			t.Fatalf("listed %v, %v", listed, err)
		}
		// The same folders elsewhere, without git's file commondir.
		at := filepath.Join(r.common, swapped)
		rest, err := filepath.Rel(at, listed[0].Dir)
		if err != nil {
			t.Fatal(err)
		}
		theirs := fill(t, filepath.Join(outside, rest), 4<<10)
		if err := os.RemoveAll(at); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, at); err != nil {
			t.Fatal(err)
		}
		if ev, err := listed[0].Clean(); err == nil || ev.Removed {
			t.Errorf("%s: %+v, %v; want a refusal", swapped, ev, err)
		}
		if !exists(t, theirs) {
			t.Errorf("%s: a cache outside was removed", swapped)
		}
	}
}

// linkedCache puts a link to a cache elsewhere where the cache of worktree a
// would be, and beside it 1 KiB that an interrupted deletion left.
func linkedCache(t *testing.T, r *repo) (link, target string) {
	t.Helper()
	target = fill(t, application.BuildCacheDir(t.TempDir()), 4<<10)
	link = r.worktree("a")
	fill(t, removingPath(link), 1<<10)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	return link, target
}

// A link beside it does not hide what an interrupted deletion left.
func TestAll_FindsTheLeftoverBesideALink(t *testing.T) {
	r := newRepo(t)
	link, _ := linkedCache(t, r)
	main := application.BuildCacheDir(r.common)
	own, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if caches, err := List(main); err != nil || len(caches) != 1 || caches[0].Size != 1<<10+own.Size() {
		t.Errorf("listed %+v, %v; want the size of the leftover and of the link, not of its target", caches, err)
	}
	listed, err := All(main)
	if err != nil || len(listed) != 1 {
		t.Fatalf("listed %v, %v; want one", listed, err)
	}
	if ev, err := listed[0].Clean(); err != nil || !ev.Removed || exists(t, removingPath(link)) {
		t.Errorf("%+v, %v; want the leftover removed", ev, err)
	}
}

// Of the link itself no more than the link is touched.
func TestAll_LeavesTheTargetOfALink(t *testing.T) {
	for name, remove := range map[string]func(r *repo) error{
		"clean": func(r *repo) error {
			listed, err := All(application.BuildCacheDir(r.common))
			for _, l := range listed {
				_, one := l.Clean()
				err = errors.Join(err, one)
			}
			return err
		},
		"trim": func(r *repo) error { return r.trim(application.BuildCacheDir(r.common), "1") },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t)
			link, target := linkedCache(t, r)
			if err := remove(r); err != nil {
				t.Fatal(err)
			}
			if exists(t, removingPath(link)) {
				t.Error("the leftover is still there")
			}
			if size, err := Size(target); err != nil || size != 4<<10 {
				t.Errorf("the target has %d bytes, %v; want all of them", size, err)
			}
		})
	}
}

// git makes no entry with such a name, so a cache in one is not listed, removed
// or printed.
func TestList_IgnoresNamesGitDoesNotMake(t *testing.T) {
	r := newRepo(t)
	main := r.used(application.BuildCacheDir(r.common), 4, time.Hour)
	for _, name := range []string{".git", "a\nall is well", "b\x1b[2J"} {
		fill(t, application.BuildCacheDir(r.entry(name)), 1<<10)
	}
	if caches, err := List(main); err != nil || len(caches) != 1 {
		t.Errorf("listed %d caches, %v; want the main checkout's alone", len(caches), err)
	}
}

// git's entry of a worktree can become a link after the list was made.
func TestClean_FollowsNoLinkedEntry(t *testing.T) {
	r, other := newRepo(t), newRepo(t)
	theirs := fill(t, application.BuildCacheDir(other.common), 4<<10)
	dir := r.used(r.worktree("a"), 4, time.Hour)
	if err := os.RemoveAll(r.entry("a")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other.common, r.entry("a")); err != nil {
		t.Fatal(err)
	}
	if ev, err := Clean(dir); err == nil || ev.Removed {
		t.Errorf("%+v, %v; want a refusal", ev, err)
	}
	if !exists(t, theirs) {
		t.Error("another repository's cache was removed")
	}
}
