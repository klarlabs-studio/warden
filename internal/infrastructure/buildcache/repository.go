package buildcache

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/infrastructure/runhistory"
)

// A linked worktree has its own git dir, <common>/worktrees/<name>, and so its
// own build cache. Nobody runs warden again in a worktree that is done with,
// so each run looks after the caches of the whole repository (#584).
//
// This reads git's files instead of asking git: it runs at the end of every
// gate, and what it needs is in two of them.

// found is one build cache of the repository.
type found struct {
	common string // the git folder that all worktrees share
	dir    string
	used   time.Time
	// gone means that the worktree's folder no longer exists.
	gone bool
	// rest means that an interrupted deletion left something of an earlier
	// cache, and there may be no cache at dir.
	rest bool
}

// commonDir is the git dir that all worktrees of the repository share, given
// one worktree's cache.
func commonDir(own string) string {
	gitDir := filepath.Dir(filepath.Dir(filepath.Clean(own)))
	if parent := filepath.Dir(gitDir); filepath.Base(parent) == "worktrees" && filepath.Base(gitDir) != ".git" {
		// A link is no entry that git made, and is not to be followed.
		if _, err := os.Lstat(filepath.Join(gitDir, "commondir")); err == nil || isLink(gitDir) {
			return filepath.Dir(parent)
		}
	}
	return gitDir
}

// repositoryCaches lists the caches of the repository that the cache at own
// belongs to, the most recently used first. An error means that there can be
// more: the list of linked worktrees, or a folder in it, could not be read.
func repositoryCaches(own string) ([]found, error) {
	own = filepath.Clean(own)
	common := commonDir(own)
	var all []found
	var unknown []error
	add := func(dir string, gone bool) {
		c := found{common: common, dir: dir, used: lastUse(dir), gone: gone, rest: isDir(removingPath(dir))}
		_, err := os.Lstat(dir)
		if err == nil || c.rest {
			all = append(all, c)
		} else if !errors.Is(err, fs.ErrNotExist) {
			unknown = append(unknown, err)
		}
	}
	// A link could lead anywhere, and what is found here gets removed.
	switch isFolder, there, err := folder(filepath.Dir(own)); {
	case err != nil:
		unknown = append(unknown, err)
	case isFolder:
		add(own, false)
	case there:
		unknown = append(unknown, fmt.Errorf("%s is not a folder", filepath.Dir(own)))
	}
	addOther := func(gitDir string, gone func(string) bool) {
		dir := application.BuildCacheDir(gitDir)
		// A link is no cache, but can lie beside what is left of one. Then both
		// go, and what the link leads to stays.
		if dir == own || isLink(dir) && !isDir(removingPath(dir)) {
			return
		}
		for _, parent := range []string{gitDir, filepath.Dir(dir)} {
			isFolder, _, err := folder(parent)
			if err != nil {
				unknown = append(unknown, err)
			}
			if !isFolder {
				return
			}
		}
		add(dir, gone(gitDir))
	}
	addOther(common, func(string) bool { return false })
	worktrees := filepath.Join(common, "worktrees")
	entries, err := linkedWorktrees(worktrees)
	for _, e := range entries {
		// git makes neither of these names, so it is no worktree's.
		if e.Name() == ".git" || strings.ContainsFunc(e.Name(), unicode.IsControl) {
			continue
		}
		addOther(filepath.Join(worktrees, e.Name()), folderGone)
	}
	slices.SortStableFunc(all, func(a, b found) int { return b.used.Compare(a.used) })
	return all, errors.Join(append(unknown, err)...)
}

// folder reports whether path is a folder itself, not a link to one, and whether
// anything is there. An error means that nobody knows.
func folder(path string) (isFolder, there bool, err error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return info.IsDir(), true, nil
}

// linkedWorktrees reads git's folder of linked worktrees, which is absent
// without any. A link in its place is not followed.
func linkedWorktrees(dir string) ([]fs.DirEntry, error) {
	isFolder, there, err := folder(dir)
	if there && !isFolder {
		err = fmt.Errorf("%s is not a folder", dir)
	}
	if err != nil || !there {
		return nil, err
	}
	return os.ReadDir(dir)
}

// isDir reports whether path is a directory itself, not a link to one.
func isDir(path string) bool {
	is, _, _ := folder(path)
	return is
}

func isLink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&fs.ModeSymlink != 0
}

// folderGone reports whether the folder of the linked worktree with git's
// entry gitDir does not exist. Anything unclear counts as existing, and so
// does a locked worktree: that is how git is told about a removable volume.
func folderGone(gitDir string) bool {
	if _, err := os.Lstat(filepath.Join(gitDir, "locked")); !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	dotGit := dotGitOf(gitDir)
	if dotGit == "" {
		return false
	}
	_, err := os.Lstat(dotGit)
	return errors.Is(err, fs.ErrNotExist)
}

// UsedPath is the file whose modification time records the last use of the
// cache at dir.
func UsedPath(dir string) string { return filepath.Clean(dir) + ".used" }

// stampUse records that the cache at dir is used now, if there is one. A stamp
// that cannot be written only makes the cache look older than it is.
func stampUse(dir string) {
	if _, err := os.Lstat(dir); err != nil {
		return
	}
	if p, err := placeOf(dir); err == nil {
		defer p.close()
		p.rel += ".used"
		p.touch(time.Now())
	}
}

// lastUse is when the cache at dir was last used, as far as warden's files
// beside it tell; zero when none does. Versions before 0.57 leave no stamp, but
// the time of their last check and, in a linked worktree, of the last run they
// recorded. The history of the main checkout holds the runs of all worktrees.
// The date of dir itself says nothing: builds write further down.
func lastUse(dir string) time.Time {
	files := []string{UsedPath(dir), filepath.Clean(dir) + ".checked"}
	if gitDir := filepath.Dir(filepath.Dir(filepath.Clean(dir))); gitDir != commonDir(dir) {
		files = append(files, runhistory.Path(gitDir))
	}
	var last time.Time
	for _, path := range files {
		if info, err := os.Lstat(path); err == nil && info.ModTime().After(last) {
			last = info.ModTime()
		}
	}
	return last
}

// remove deletes the cache unless a run holds it or has used it since it was
// listed.
func (c found) remove() (removed bool, err error) {
	ev, err := removeExclusive(c.common, c.dir, func() bool { return !lastUse(c.dir).After(c.used) })
	return ev.Removed, err
}

// trim removes the caches of worktrees whose folder is gone, then the least
// recently used ones until the rest take no more than bound together. own is
// the cache of the checkout the run was in. A cache that is over the bound
// alone goes without taking others with it: no removal makes room for it.
//
// Going from the most recently used to the least, it stops measuring at the
// first cache that no longer fits, since all after that go anyway. So a check
// that removes nothing walks no more than the bound.
//
// A cache that cannot be measured or removed stays, and the rest goes on.
func trim(own string, bound int64, report func(string)) error {
	var errs []error
	evict := func(c found, why string) {
		size, _ := Size(c.dir) // for the message; before the lock, so no run finds the cache busy meanwhile
		removed, err := c.remove()
		switch {
		case err != nil:
			errs = append(errs, err)
			report(fmt.Sprintf("could not remove build cache %s: %v (the run's result is not affected)", c.dir, err))
		case removed:
			report(fmt.Sprintf("removed build cache %s (%s): %s", c.dir, FormatSize(size), why))
		}
	}
	// finish deletes what an interrupted deletion left, and only that.
	finish := func(c found) {
		size, _ := Size(removingPath(c.dir))
		if _, err := removeExclusive(c.common, c.dir, func() bool { return false }); err != nil {
			errs = append(errs, err)
			report(fmt.Sprintf("could not finish removing build cache %s: %v (the run's result is not affected)", c.dir, err))
		} else if !isDir(removingPath(c.dir)) {
			report(fmt.Sprintf("finished removing build cache %s (%s): the last cleanup was interrupted", c.dir, FormatSize(size)))
		}
	}
	overBound := "over the limit of " + FormatSize(bound) + " for all build caches of this repository"
	caches, err := repositoryCaches(own)
	if err != nil {
		return nil // which ones are the least recently used is not known
	}
	left, full := bound, false
	for _, c := range caches {
		if c.rest {
			finish(c)
		}
		if c.gone {
			evict(c, "its worktree's folder is gone")
			continue
		}
		if full {
			evict(c, overBound)
			continue
		}
		size, err := sizeUpTo(c.dir, bound)
		switch {
		case err != nil:
			errs = append(errs, err)
		case size > bound:
			evict(c, overBound)
		case size > left:
			full = true
			evict(c, overBound)
		default:
			left -= size
		}
	}
	return errors.Join(errs...)
}
