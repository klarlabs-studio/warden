package cli

import (
	"errors"
	"fmt"
	"io"

	"go.klarlabs.de/warden/internal/infrastructure/buildcache"
)

// cleanAllBuildCaches removes the build caches of every worktree of the
// repository that the cache at own belongs to. One that cannot be removed, or
// that a run is using, stays, and the rest goes on.
func cleanAllBuildCaches(own string, stdout, stderr io.Writer) int {
	dirs := buildcache.All(own)
	if len(dirs) == 0 {
		_, _ = fmt.Fprintln(stdout, "this repository has no build cache")
		return 0
	}
	code, removed, freed := 0, 0, int64(0)
	for _, dir := range dirs {
		ev, err := buildcache.Clean(dir)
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
	_, _ = fmt.Fprintf(stdout, "removed %d of %d build cache(s) of this repository, %s\n", removed, len(dirs), buildcache.FormatSize(freed))
	return code
}

// listBuildCaches is cleanAllBuildCaches' dry run.
func listBuildCaches(own string, stdout io.Writer) {
	caches := buildcache.List(own)
	if len(caches) == 0 {
		_, _ = fmt.Fprintln(stdout, "this repository has no build cache")
		return
	}
	var total int64
	for _, c := range caches {
		total += c.Size
		used := "last use unknown"
		if !c.Used.IsZero() {
			used = "last used " + c.Used.Local().Format("2006-01-02 15:04")
		}
		where := c.Worktree
		if where == "" {
			where = c.Dir
		}
		if c.Gone {
			where += " (this folder is gone)"
		}
		_, _ = fmt.Fprintf(stdout, "%10s  %s  %s\n", sizeOf(c), used, where)
	}
	_, _ = fmt.Fprintf(stdout, "`warden clean --all` would remove %d build cache(s), %s; nothing was removed now\n", len(caches), buildcache.FormatSize(total))
}

func sizeOf(c buildcache.Cache) string {
	if c.Err != nil {
		return "size unknown"
	}
	return buildcache.FormatSize(c.Size)
}
