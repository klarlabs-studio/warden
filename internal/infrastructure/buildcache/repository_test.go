package buildcache

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/infrastructure/filelock"
)

var noon = time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

// repo lays out what git and warden leave on disk for a repository with
// linked worktrees.
type repo struct {
	t      *testing.T
	common string // the git dir all worktrees share
	said   []string
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	return &repo{t: t, common: filepath.Join(t.TempDir(), ".git")}
}

func (r *repo) write(path, content string) {
	r.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *repo) entry(name string) string { return filepath.Join(r.common, "worktrees", name) }

// worktree adds a linked worktree and returns where its cache goes.
func (r *repo) worktree(name string) string {
	r.t.Helper()
	dotGit := filepath.Join(r.t.TempDir(), name, ".git")
	r.write(dotGit, "gitdir: "+r.entry(name)+"\n")
	r.write(filepath.Join(r.entry(name), "gitdir"), dotGit+"\n")
	r.write(filepath.Join(r.entry(name), "commondir"), "../..\n")
	return application.BuildCacheDir(r.entry(name))
}

// deleteFolder removes the worktree's folder and leaves git's entry, as
// deleting it by hand does.
func (r *repo) deleteFolder(name string) {
	r.t.Helper()
	dotGit, err := os.ReadFile(filepath.Join(r.entry(name), "gitdir"))
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Dir(strings.TrimSpace(string(dotGit)))); err != nil {
		r.t.Fatal(err)
	}
}

// used fills the cache at dir with kib KiB, last used age before noon.
func (r *repo) used(dir string, kib int, age time.Duration) string {
	r.t.Helper()
	fill(r.t, dir, kib<<10)
	r.write(UsedPath(dir), "")
	r.setTime(UsedPath(dir), age)
	return dir
}

func (r *repo) setTime(path string, age time.Duration) {
	r.t.Helper()
	if err := os.Chtimes(path, noon.Add(-age), noon.Add(-age)); err != nil {
		r.t.Fatal(err)
	}
}

// trim is the end of a run in the worktree whose cache is own.
func (r *repo) trim(own, max string) error {
	r.t.Helper()
	m := Manager{
		Getenv: func(string) string { return max },
		Now:    func() time.Time { return noon },
		Report: func(line string) { r.said = append(r.said, line) },
	}
	return m.Trim(own)
}

func (r *repo) wantKept(dirs map[string]bool) {
	r.t.Helper()
	for dir, kept := range dirs {
		if exists(r.t, dir) != kept {
			r.t.Errorf("%s: present = %v, want %v\nsaid: %q", dir, !kept, kept, r.said)
		}
	}
}

// TestTrim_AllWorktreesTogether: each cache is under the limit, together they
// are over it. The least recently used go, from whichever worktree the run
// was in, and the output names each with its size.
func TestTrim_AllWorktreesTogether(t *testing.T) {
	for _, from := range []string{"main", "linked"} {
		t.Run("run in "+from, func(t *testing.T) {
			r := newRepo(t)
			main := r.used(application.BuildCacheDir(r.common), 4, 3*time.Hour)
			oldest := r.used(r.worktree("oldest"), 3, 72*time.Hour)
			newer := r.used(r.worktree("newer"), 4, time.Hour)
			own := map[string]string{"main": main, "linked": newer}[from]

			if err := r.trim(own, "10KiB"); err != nil {
				t.Fatal(err)
			}
			r.wantKept(map[string]bool{main: true, newer: true, oldest: false})
			if len(r.said) != 1 || !strings.Contains(r.said[0], oldest) || !strings.Contains(r.said[0], "3.0 KiB") {
				t.Errorf("said %q, want one line with the removed cache and its size", r.said)
			}
			if !exists(t, filepath.Join(r.entry("oldest"), "gitdir")) {
				t.Error("git's entry of the worktree was touched")
			}
		})
	}
}

// TestTrim_UnderTheLimitSaysNothing: exactly the limit is still within it.
func TestTrim_UnderTheLimitSaysNothing(t *testing.T) {
	r := newRepo(t)
	main := r.used(application.BuildCacheDir(r.common), 4, time.Hour)
	linked := r.used(r.worktree("a"), 4, 2*time.Hour)
	if err := r.trim(main, "8KiB"); err != nil {
		t.Fatal(err)
	}
	r.wantKept(map[string]bool{main: true, linked: true})
	if len(r.said) != 0 {
		t.Errorf("said %q, want nothing", r.said)
	}
}

// TestTrim_NeverRemovesACacheInUse: a gate's cache that is by far the oldest,
// one of a worktree whose folder is gone, and one that an older warden holds,
// which locks it shared.
func TestTrim_NeverRemovesACacheInUse(t *testing.T) {
	r := newRepo(t)
	main := r.used(application.BuildCacheDir(r.common), 4, time.Hour)
	busy := r.worktree("busy")
	gone := r.worktree("gone")
	idle := r.used(r.worktree("idle"), 4, 2*time.Hour)
	older := r.used(r.worktree("older"), 4, 99*time.Hour)
	lock, err := os.OpenFile(LockPath(older), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	if err := filelock.Shared(lock); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{busy, gone} {
		held, _, err := Hold(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer held.Release()
		r.used(dir, 4, 99*time.Hour)
	}
	r.deleteFolder("gone")

	if err := r.trim(main, "5KiB"); err != nil {
		t.Fatal(err)
	}
	r.wantKept(map[string]bool{main: true, busy: true, gone: true, older: true, idle: false})
}

// TestTrim_WorktreeFolderGone: its cache goes even under the limit; git's
// entry stays. A worktree under `git worktree lock` counts as there:
// its volume comes back.
func TestTrim_WorktreeFolderGone(t *testing.T) {
	r := newRepo(t)
	main := r.used(application.BuildCacheDir(r.common), 1, time.Hour)
	gone := r.used(r.worktree("gone"), 1, time.Minute)
	locked := r.used(r.worktree("locked"), 1, time.Minute)
	there := r.used(r.worktree("there"), 1, time.Minute)
	relative := r.used(r.worktree("relative"), 1, time.Minute)
	r.deleteFolder("gone")
	r.deleteFolder("locked")
	r.write(filepath.Join(r.entry("locked"), "locked"), "")
	// worktree.useRelativePaths: the path starts at git's entry.
	r.write(filepath.Join(filepath.Dir(r.common), "rel", ".git"), "")
	r.write(filepath.Join(r.entry("relative"), "gitdir"), "../../../rel/.git\n")

	if err := r.trim(main, ""); err != nil {
		t.Fatal(err)
	}
	r.wantKept(map[string]bool{main: true, gone: false, locked: true, there: true, relative: true})
	if !exists(t, filepath.Join(r.entry("gone"), "gitdir")) {
		t.Error("git's entry of the worktree was touched")
	}
	if len(r.said) != 1 || !strings.Contains(r.said[0], gone) || !strings.Contains(r.said[0], "folder is gone") {
		t.Errorf("said %q, want one line about the worktree without a folder", r.said)
	}
}

// TestTrim_ACacheOverTheLimitAloneGoesAlone: it can never fit, so no other
// cache is removed to make room for it.
func TestTrim_ACacheOverTheLimitAloneGoesAlone(t *testing.T) {
	r := newRepo(t)
	main := r.used(application.BuildCacheDir(r.common), 9, time.Minute)
	linked := r.used(r.worktree("a"), 4, time.Hour)
	if err := r.trim(main, "8KiB"); err != nil {
		t.Fatal(err)
	}
	r.wantKept(map[string]bool{main: false, linked: true})
}

// TestTrim_LastUseWithoutAStamp: caches filled by an older warden have no
// stamp. Its other files tell; the folder's own date does not.
func TestTrim_LastUseWithoutAStamp(t *testing.T) {
	r := newRepo(t)
	main := r.used(application.BuildCacheDir(r.common), 4, time.Hour)
	recent, old := r.worktree("recent"), r.worktree("old")
	for _, dir := range []string{recent, old} {
		fill(t, dir, 4<<10)
	}
	history := filepath.Join(filepath.Dir(recent), "history.jsonl")
	r.write(history, "")
	r.setTime(history, 2*time.Hour)
	r.setTime(recent, 500*time.Hour)
	r.write(recent+".checked", "")
	r.setTime(recent+".checked", 400*time.Hour)
	r.write(old+".checked", "")
	r.setTime(old+".checked", 50*time.Hour)
	r.setTime(old, 0)

	if err := r.trim(main, "9KiB"); err != nil {
		t.Fatal(err)
	}
	r.wantKept(map[string]bool{main: true, recent: true, old: false})
}

// TestTrim_TheClonesHistoryIsNoUse: every worktree's runs are in the history
// beside the main checkout's cache (#589), which says nothing about that cache.
func TestTrim_TheClonesHistoryIsNoUse(t *testing.T) {
	r := newRepo(t)
	main := r.used(application.BuildCacheDir(r.common), 4, 50*time.Hour)
	linked := r.used(r.worktree("a"), 4, time.Hour)
	history := filepath.Join(filepath.Dir(main), "history.jsonl")
	r.write(history, "")
	r.setTime(history, 0)
	for _, stamp := range []bool{true, false} {
		if !stamp { // as an older warden left it
			r.used(main, 4, 0)
			if err := os.Remove(UsedPath(main)); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(CheckedPath(main)); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.trim(linked, "5KiB"); err != nil {
			t.Fatal(err)
		}
		r.wantKept(map[string]bool{main: false, linked: true})
	}
}

// TestClean_CountsAnEmptyLeftover: what an interrupted deletion left is removed
// and reported, whatever its size.
func TestClean_CountsAnEmptyLeftover(t *testing.T) {
	r := newRepo(t)
	dir := application.BuildCacheDir(r.common)
	if err := os.MkdirAll(filepath.Join(removingPath(dir), "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if ev, err := Clean(dir); err != nil || !ev.Removed || exists(t, removingPath(dir)) {
		t.Errorf("%+v, %v; want it removed and said", ev, err)
	}
	if ev, err := Clean(dir); err != nil || ev.Removed {
		t.Errorf("again: %+v, %v", ev, err)
	}
}

// TestHold_StampsTheUse: taking and releasing a cache both count as use, and
// a repository without a cache gets no new file.
func TestHold_StampsTheUse(t *testing.T) {
	r := newRepo(t)
	dir := application.BuildCacheDir(r.common)
	hold := func() *Held {
		held, _, err := Hold(dir)
		if err != nil {
			t.Fatal(err)
		}
		return held
	}
	hold().Release()
	if exists(t, UsedPath(dir)) {
		t.Error("a use was recorded where there is no cache")
	}
	held := hold()
	fill(t, dir, 1) // the first build
	held.Release()
	if !exists(t, UsedPath(dir)) {
		t.Fatal("the first build's use was not recorded")
	}
	r.setTime(UsedPath(dir), 500*time.Hour)
	held = hold()
	if at := lastUse(dir); time.Since(at) > time.Minute {
		t.Errorf("last use after taking the cache = %v, want now", at)
	}
	r.setTime(UsedPath(dir), 500*time.Hour)
	held.Release()
	if at := lastUse(dir); time.Since(at) > time.Minute {
		t.Errorf("last use after the run = %v, want now", at)
	}
}

// TestTrim_UsedAgainMeanwhile: a run took and released the cache after it was
// chosen for removal.
func TestTrim_UsedAgainMeanwhile(t *testing.T) {
	r := newRepo(t)
	dir := r.used(r.worktree("a"), 4, 50*time.Hour)
	chosen := found{common: r.common, dir: dir, used: lastUse(dir)}
	r.setTime(UsedPath(dir), 0)
	if removed, err := chosen.remove(); err != nil || removed {
		t.Fatalf("removed = %v, %v; want it kept", removed, err)
	}
	r.wantKept(map[string]bool{dir: true})
}

// TestTrim_OncePerHourForTheRepository: a check in one worktree counts for
// all, so many worktrees do not each walk every cache.
func TestTrim_OncePerHourForTheRepository(t *testing.T) {
	r := newRepo(t)
	main := r.used(application.BuildCacheDir(r.common), 4, time.Hour)
	linked := r.used(r.worktree("a"), 4, 2*time.Hour)
	if err := r.trim(main, "1MiB"); err != nil {
		t.Fatal(err)
	}
	if err := r.trim(linked, "1KiB"); err != nil {
		t.Fatal(err)
	}
	r.wantKept(map[string]bool{main: true, linked: true})
}

// TestTrim_FollowsNoSymlink: a link where another worktree's cache would be
// leads out of the repository.
func TestTrim_FollowsNoSymlink(t *testing.T) {
	r := newRepo(t)
	main := r.used(application.BuildCacheDir(r.common), 4, time.Hour)
	outside := t.TempDir()
	cache := fill(t, application.BuildCacheDir(outside), 9<<10)
	link := func(target, at string) {
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, at); err != nil {
			t.Skip("no symlinks here:", err)
		}
	}
	link(outside, r.entry("entry"))
	r.worktree("warden")
	link(filepath.Join(outside, "warden"), filepath.Join(r.entry("warden"), "warden"))
	link(cache, r.worktree("cache"))
	if err := r.trim(main, "5KiB"); err != nil {
		t.Fatal(err)
	}
	r.wantKept(map[string]bool{main: true, cache: true})
	if len(r.said) != 0 {
		t.Errorf("said %q, want nothing", r.said)
	}
}

// TestTrim_FailedRemovalGoesOn: a cache that cannot be removed stays whole, is
// said, and does not keep the next one.
func TestTrim_FailedRemovalGoesOn(t *testing.T) {
	r := newRepo(t)
	main := r.used(application.BuildCacheDir(r.common), 4, time.Hour)
	stuck := r.used(r.worktree("stuck"), 4, 2*time.Hour)
	next := r.used(r.worktree("next"), 4, 3*time.Hour)
	artifact := filepath.Join(stuck, "cargo-target", "debug", "artifact")
	if runtime.GOOS == "windows" {
		// Windows moves no folder with an open file in it.
		f, err := os.Open(artifact)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
	} else {
		readOnly(t, filepath.Dir(stuck))
	}
	if err := r.trim(main, "5KiB"); err == nil {
		t.Error("the failed removal was not returned")
	}
	r.wantKept(map[string]bool{main: true, artifact: true, next: false})
	if len(r.said) != 2 || !strings.Contains(r.said[0], "could not remove build cache "+stuck) {
		t.Errorf("said %q, want the failure and the removal", r.said)
	}
}

func readOnly(t *testing.T, dir string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root may write into a read-only folder")
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
}

// TestTrim_InterruptedDeletion stops a deletion half way, as Ctrl-C does. The
// name a run uses is free by then, so it never takes the half for a cache, and
// the next cleanup deletes the rest and keeps the cache made since.
func TestTrim_InterruptedDeletion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a read-only folder stops the deletion half way, which Windows does not have")
	}
	r := newRepo(t)
	main := r.used(application.BuildCacheDir(r.common), 1, time.Hour)
	dir := r.used(r.worktree("a"), 4, 2*time.Hour)
	readOnly(t, filepath.Join(dir, "cargo-target", "debug"))
	if _, err := (found{common: r.common, dir: dir, used: lastUse(dir)}).remove(); err == nil {
		t.Fatal("the deletion was not stopped")
	}
	r.wantKept(map[string]bool{dir: false, removingPath(dir): true})
	if err := os.Chmod(filepath.Join(removingPath(dir), "cargo-target", "debug"), 0o700); err != nil {
		t.Fatal(err)
	}

	r.used(dir, 1, time.Minute) // a run built anew
	held, _, err := Hold(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.trim(main, "1MiB"); err != nil {
		t.Fatal(err)
	}
	r.wantKept(map[string]bool{dir: true, removingPath(dir): true}) // in use: nothing is touched
	held.Release()
	r.setTime(CheckedPath(main), 2*time.Hour)
	if err := r.trim(main, "1MiB"); err != nil {
		t.Fatal(err)
	}
	r.wantKept(map[string]bool{main: true, dir: true, removingPath(dir): false})
	if len(r.said) != 1 || !strings.Contains(r.said[0], "4.0 KiB") {
		t.Errorf("said %q, want the rest and its size", r.said)
	}
}

// TestRemove_LeavesNoPartOfAPrunedWorktree: git pruned the entry after the
// caches were listed. Making the lock file must not bring it back.
func TestRemove_LeavesNoPartOfAPrunedWorktree(t *testing.T) {
	r := newRepo(t)
	dir := r.worktree("pruned")
	if err := os.RemoveAll(r.entry("pruned")); err != nil {
		t.Fatal(err)
	}
	if removed, err := (found{common: r.common, dir: dir}).remove(); err != nil || removed {
		t.Fatalf("removed = %v, %v; want nothing to do", removed, err)
	}
	if exists(t, r.entry("pruned")) {
		t.Error("the pruned worktree's entry is back")
	}
}
