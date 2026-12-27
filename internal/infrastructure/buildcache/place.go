package buildcache

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"go.klarlabs.de/warden/internal/infrastructure/rootfile"
)

// place is a path under the git folder that all worktrees share. Everything that
// makes, changes or removes a file there goes through the opened folder: a gate's
// step can put a link in place of any of them, and none leads out of it.
type place struct {
	root *os.Root
	rel  string
}

func placeOf(dir string) (*place, error) { return placeIn(commonDir(dir), dir) }

func placeIn(common, dir string) (*place, error) {
	rel, err := filepath.Rel(common, filepath.Clean(dir))
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(common)
	if err != nil {
		return nil, err
	}
	return &place{root: root, rel: rel}, nil
}

func (p *place) close() { _ = p.root.Close() }

// reachable is an error when a link on the way to the cache at dir leads out of
// the git folder. No cache there is fine.
func reachable(common, dir string) error {
	p, err := placeIn(common, dir)
	if err == nil {
		defer p.close()
		_, err = p.root.Lstat(p.rel)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// openLock opens the lock file of the cache at p, or makes it.
func (p *place) openLock() (*os.File, error) {
	f, _, err := rootfile.Open(p.root, p.rel+".lock", os.O_RDWR|os.O_CREATE)
	return f, err
}

// touch gives the file at p the time now, and makes it if need be.
func (p *place) touch(now time.Time) {
	if f, _, err := rootfile.Open(p.root, p.rel, os.O_RDWR|os.O_CREATE); err == nil {
		_ = f.Close()
		_ = p.root.Chtimes(p.rel, now, now)
	}
}
