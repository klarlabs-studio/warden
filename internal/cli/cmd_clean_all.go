package cli

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"

	"go.klarlabs.de/warden/internal/infrastructure/buildcache"
)

// cleanAllBuildCaches removes the build caches of every worktree of the
// repository that the cache at own belongs to. One that cannot be removed, or
// that a run is using, stays, and the rest goes on. So it does when the list of
// worktrees cannot be read, for the caches that are known.
func cleanAllBuildCaches(own string, stdout, stderr io.Writer) int {
	caches, listErr := buildcache.All(own)
	if len(caches) == 0 && listErr == nil {
		_, _ = fmt.Fprintln(stdout, "this repository has no build cache")
		return 0
	}
	code, removed, freed := 0, 0, int64(0)
	if listErr != nil {
		code = fail(stderr, fmt.Errorf("the list of build caches is incomplete: the list of worktrees cannot be read: %w", listErr))
	}
	for _, c := range caches {
		dir := c.Dir
		ev, err := c.Clean()
		switch {
		case errors.Is(err, buildcache.ErrBusy):
			_, _ = fmt.Fprintf(stderr, "warden: build cache %s is in use by a running warden (a hook or watcher); it stays — try again when it finishes\n", dir)
			if code == 0 {
				code = exitContention
			}
		case err != nil:
			code = fail(stderr, fmt.Errorf("build cache %s: %w", dir, err))
		case ev.Removed:
			_, _ = fmt.Fprintf(stdout, "removed build cache %s (%s)\n", dir, buildcache.FormatSize(ev.Size))
			removed++
			freed += ev.Size
		}
	}
	_, _ = fmt.Fprintf(stdout, "removed %d of %d build cache(s) of this repository, %s\n", removed, len(caches), buildcache.FormatSize(freed))
	return code
}

// listBuildCaches is cleanAllBuildCaches' dry run.
func listBuildCaches(own string, stdout io.Writer) int {
	caches, listErr := buildcache.List(own)
	if len(caches) == 0 && listErr == nil {
		_, _ = fmt.Fprintln(stdout, "this repository has no build cache")
		return 0
	}
	for _, c := range caches {
		used := "last use unknown"
		if !c.Used.IsZero() {
			used = "last used " + c.Used.Local().Format("2006-01-02 15:04")
		}
		where := c.Worktree
		if where == "" {
			where = c.Dir
		}
		if strings.ContainsFunc(where, unicode.IsControl) {
			where = strconv.Quote(where) // it comes from a file that a step can write
		}
		if c.Gone {
			where += " (this folder is gone)"
		}
		_, _ = fmt.Fprintf(stdout, "%10s  %s  %s\n", sizeOf(c), used, where)
	}
	_, _ = fmt.Fprintf(stdout, "`warden clean --all` would remove up to %d build cache(s), %s; one that a run is using stays. Nothing was removed now\n",
		len(caches), totalSize(caches, listErr))
	if listErr != nil {
		return 1
	}
	return 0
}

// totalSize is what caches take together, and what is not in that number.
// listErr is List's.
func totalSize(caches []buildcache.Cache, listErr error) string {
	var total int64
	unmeasured := 0
	for _, c := range caches {
		total += c.Size
		if c.Err != nil {
			unmeasured++
		}
	}
	var missing []string
	if unmeasured > 0 {
		missing = append(missing, fmt.Sprintf("%d could not be measured", unmeasured))
	}
	if listErr != nil {
		missing = append(missing, "the list of worktrees cannot be read: "+listErr.Error())
	}
	if len(missing) == 0 {
		return buildcache.FormatSize(total)
	}
	return "at least " + buildcache.FormatSize(total) + " (" + strings.Join(missing, "; ") + ")"
}

func sizeOf(c buildcache.Cache) string {
	if c.Err != nil {
		return "size unknown"
	}
	return buildcache.FormatSize(c.Size)
}
