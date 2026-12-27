// Package buildcache bounds and removes warden's build caches: the directory
// steps redirect a compiled toolchain's cache into (see steps/buildcache.go),
// so a fresh worktree does not force a cold rebuild. Every checkout of a
// repository has its own; one bound covers them together (repository.go).
//
// Nothing else ever shrinks that directory. A Rust target dir grows with every
// toolchain, profile and dependency bump, and left alone it reaches tens of
// gigabytes in a clone nobody thinks of as large (#363). The bound is coarse
// on purpose: over it, whole caches go. A partial eviction would need to
// know which of a toolchain's files belong together, and losing the cache
// costs one cold build and nothing else.
//
// Runs of one checkout take turns on the cache through a lock file beside it. A
// run holds the lock EXCLUSIVE from before its worktree exists until its steps
// are over, and removal takes it the same way. Neither waits: a run that finds
// the cache busy builds without it, and removal skips it.
package buildcache

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/infrastructure/filelock"
)

// EnvMax names the environment variable that overrides the bound. An
// environment variable rather than a .warden.yaml key on purpose: an older
// warden rejects a configuration with a key it does not know, so a new key
// would block every commit on a machine that has not upgraded yet.
const EnvMax = "WARDEN_BUILD_CACHE_MAX"

// DefaultBound is what all build caches of a repository may take together
// before a finished run removes some.
const DefaultBound int64 = 5 << 30

// ErrBusy means another warden run is using the cache, so it was not removed.
var ErrBusy = errors.New("the build cache is in use by a running warden")

// unitSizes maps a size suffix, lower-cased, to its multiplier. A bare K, M,
// G or T is binary, as in docker's and podman's --memory; the SI spellings
// are decimal.
var unitSizes = map[string]float64{
	"": 1, "b": 1,
	"k": 1 << 10, "kib": 1 << 10, "kb": 1e3,
	"m": 1 << 20, "mib": 1 << 20, "mb": 1e6,
	"g": 1 << 30, "gib": 1 << 30, "gb": 1e9,
	"t": 1 << 40, "tib": 1 << 40, "tb": 1e12,
}

// ParseSize reads a size such as "5GiB", "500MiB", "2G" or "1048576". Zero is
// valid and means unbounded.
func ParseSize(s string) (int64, error) {
	text := strings.TrimSpace(s)
	split := strings.IndexFunc(text, func(r rune) bool {
		return (r < '0' || r > '9') && r != '.'
	})
	number, unit := text, ""
	if split >= 0 {
		number, unit = text[:split], strings.TrimSpace(text[split:])
	}
	mult, ok := unitSizes[strings.ToLower(unit)]
	if number == "" || !ok {
		return 0, fmt.Errorf("invalid size %q: want a number with an optional unit, such as 5GiB or 500MiB", s)
	}
	n, err := strconv.ParseFloat(number, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid size %q: %w", s, err)
	}
	bytes := n * mult
	if bytes >= math.MaxInt64 {
		return 0, fmt.Errorf("invalid size %q: too large", s)
	}
	return int64(bytes), nil
}

// BoundFrom resolves the bound from getenv: DefaultBound when EnvMax is unset
// or empty, 0 (unbounded) when it says so. A value that cannot be read is an
// error, and callers must then not evict — a misread bound must never be the
// reason a cache was deleted.
func BoundFrom(getenv func(string) string) (int64, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	v := strings.TrimSpace(getenv(EnvMax))
	if v == "" {
		return DefaultBound, nil
	}
	n, err := ParseSize(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", EnvMax, err)
	}
	return n, nil
}

// Size is the total size of the regular files under dir. Symlinks are counted
// as themselves and never followed. A missing dir is empty.
func Size(dir string) (int64, error) {
	return sizeUpTo(dir, 0)
}

// errOverLimit stops a walk that has already counted past its limit.
var errOverLimit = errors.New("over limit")

// sizeUpTo is Size, except that with a positive limit it stops counting as
// soon as the total passes it and returns that partial total. Measuring is the
// expensive part of a trim (a 15 GiB cargo target is ~200k files, measured at
// 15-19s), and once the cache is over its bound the exact figure no longer
// matters: it is removed whole either way.
func sizeUpTo(dir string, limit int64) (int64, error) {
	var total int64
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		total += info.Size()
		if limit > 0 && total > limit {
			return errOverLimit
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if errors.Is(err, errOverLimit) {
		return total, nil
	}
	return total, err
}

// Eviction reports what a Clean found and did.
type Eviction struct {
	// Size is the cache's measured size before anything was removed.
	Size int64
	// Removed is true when the cache was deleted.
	Removed bool
	// Busy is true when another run held the cache, so it was left alone.
	Busy bool
}

// Clean removes the cache at dir whatever its size, and what an interrupted
// deletion left of an earlier one. It returns ErrBusy, and removes nothing, when
// another run holds the cache.
func Clean(dir string) (Eviction, error) { return cleanIn(commonDir(dir), dir) }

func cleanIn(common, dir string) (Eviction, error) {
	if err := reachable(common, dir); err != nil {
		return Eviction{}, err
	}
	size, err := Size(dir)
	if err != nil {
		return Eviction{}, err
	}
	left := isDir(removingPath(dir))
	rest, _ := Size(removingPath(dir)) // only for the message
	ev, err := removeExclusive(common, dir, nil)
	ev.Size = size + rest
	if err == nil && !ev.Busy && left && !isDir(removingPath(dir)) {
		ev.Removed = true
	}
	if err == nil && ev.Busy {
		err = ErrBusy
	}
	return ev, err
}

// removeExclusive deletes dir while holding the cache lock exclusively, and
// only then. A lock it cannot take — held by a run, or unavailable on this
// platform — removes nothing. A non-nil still is asked once the lock is held,
// and its no keeps the cache.
//
// It makes no directory for the lock: the cache may belong to a worktree that
// git is pruning, whose entry must not come back.
//
// The cache is renamed before it is deleted. Deleting takes a while and can be
// interrupted, and a run must never find half a cache under the name it uses.
// What an interrupted deletion left is deleted first.
func removeExclusive(common, dir string, still func() bool) (Eviction, error) {
	p, err := placeIn(common, dir)
	if errors.Is(err, fs.ErrNotExist) {
		return Eviction{}, nil
	}
	if err != nil {
		return Eviction{}, err
	}
	defer p.close()
	f, err := p.openLock()
	if errors.Is(err, fs.ErrNotExist) {
		return Eviction{}, nil
	}
	if err != nil {
		return Eviction{}, err
	}
	defer func() { _ = f.Close() }()
	removing := p.rel + ".removing"
	acquired, err := filelock.TryExclusive(f)
	if err != nil {
		return Eviction{}, err
	}
	if !acquired {
		return Eviction{Busy: true}, nil
	}
	defer func() { _ = filelock.Unlock(f) }()
	if err := p.root.RemoveAll(removing); err != nil {
		return Eviction{}, err
	}
	if _, err := p.root.Lstat(p.rel); errors.Is(err, fs.ErrNotExist) {
		return Eviction{}, nil
	}
	if still != nil && !still() {
		return Eviction{}, nil
	}
	if err := p.root.Rename(p.rel, removing); err != nil {
		return Eviction{}, err
	}
	if err := p.root.RemoveAll(removing); err != nil {
		return Eviction{}, err
	}
	return Eviction{Removed: true}, nil
}

// removingPath is what the cache at dir is called while it is being deleted.
func removingPath(dir string) string { return filepath.Clean(dir) + ".removing" }

// Exclusive runs fn while holding the lock of the cache at dir exclusively,
// so no run is using it (#531: `warden clean` removes step logs under it).
// It reports busy, and does not run fn, when a run holds the lock.
func Exclusive(dir string, fn func() error) (busy bool, err error) {
	f, err := openLock(dir)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	acquired, err := filelock.TryExclusive(f)
	if err != nil {
		return false, err
	}
	if !acquired {
		return true, nil
	}
	defer func() { _ = filelock.Unlock(f) }()
	return false, fn()
}

// Held is a hold on the cache, taken with Hold.
type Held struct {
	dir  string
	lock *os.File
}

// Release ends the hold at once, even while a process that inherited Lock is
// still there: a step may leave a helper running that no longer builds.
func (h *Held) Release() {
	stampUse(h.dir)
	_ = filelock.Unlock(h.lock)
	_ = h.lock.Close()
}

// Lock is the open lock file. A child that inherits it on Unix keeps the hold
// if this process dies without releasing it.
func (h *Held) Lock() *os.File { return h.lock }

// Hold takes the cache at dir for one run alone, without waiting. busy means
// that another run or a removal has the cache; held is nil unless the cache
// was taken. An older warden holds the same lock shared, which counts as busy
// too.
func Hold(dir string) (held *Held, busy bool, err error) {
	f, err := openLock(dir)
	if err != nil {
		return nil, false, err
	}
	acquired, err := filelock.TryExclusive(f)
	if err != nil || !acquired {
		_ = f.Close()
		return nil, err == nil, err
	}
	stampUse(dir)
	return &Held{dir: dir, lock: f}, false, nil
}

// LockPath is the lock file guarding the cache at dir. It sits BESIDE the
// cache rather than in it, so removing the cache never removes its lock.
func LockPath(dir string) string { return filepath.Clean(dir) + ".lock" }

func openLock(dir string) (*os.File, error) {
	if err := os.MkdirAll(commonDir(dir), 0o755); err != nil {
		return nil, err
	}
	p, err := placeOf(dir)
	if err != nil {
		return nil, err
	}
	defer p.close()
	if err := p.root.MkdirAll(filepath.Dir(p.rel), 0o755); err != nil {
		return nil, err
	}
	return p.openLock()
}

// TrimInterval is how often a repository's caches are measured at most. A trim
// runs at the end of every gate, and walking a large cache takes seconds, so a
// run within TrimInterval of the last check, in whichever worktree, skips it.
// The bound is therefore soft by up to an interval's growth, which costs disk
// space only.
const TrimInterval = time.Hour

// CheckedPath is the file whose modification time records the last trim check
// of the repository that the cache at dir belongs to. All its worktrees share
// it. It is not build-cache.checked, which older versions keep per cache.
func CheckedPath(dir string) string {
	return filepath.Join(commonDir(dir), "warden", "build-caches.checked")
}

// due reports whether the repository of the cache at dir is due a trim check,
// and if so marks it checked first, so that runs finishing together do not all
// walk its caches.
func due(dir string, now time.Time) bool {
	path := CheckedPath(dir)
	if info, err := os.Lstat(path); err == nil && now.Sub(info.ModTime()) < TrimInterval {
		return false
	}
	// path is in the shared git folder's own warden folder.
	if p, err := placeOf(filepath.Join(filepath.Dir(path), "build-cache")); err == nil {
		defer p.close()
		p.rel = filepath.Join("warden", filepath.Base(path))
		_ = p.root.Mkdir("warden", 0o755)
		p.touch(now)
	}
	return true
}

// Manager adapts the package to application.BuildCache, reading the bound
// from the environment on every trim.
type Manager struct {
	// Getenv reads EnvMax; nil means os.Getenv.
	Getenv func(string) string
	// Now is the clock for TrimInterval; nil means time.Now.
	Now func() time.Time
	// Report gets one line for each cache a trim removed or failed to remove;
	// nil means nobody is told.
	Report func(line string)
}

// Hold implements application.BuildCache.
func (Manager) Hold(dir string) (hold application.BuildCacheHold, busy bool, err error) {
	held, busy, err := Hold(dir)
	if held == nil { // never a nil *Held inside a non-nil interface
		return nil, busy, err
	}
	return held, busy, err
}

// Trim implements application.BuildCache. A bound that cannot be read
// evicts nothing.
func (m Manager) Trim(dir string) error {
	bound, err := BoundFrom(m.Getenv)
	if err != nil || bound <= 0 {
		return err
	}
	now := time.Now
	if m.Now != nil {
		now = m.Now
	}
	if !due(dir, now()) {
		return nil
	}
	report := m.Report
	if report == nil {
		report = func(string) {}
	}
	return trim(dir, bound, report)
}

// FormatSize renders n bytes in binary units, as the bound is usually written.
func FormatSize(n int64) string {
	const unit = 1 << 10
	if n < unit {
		return strconv.FormatInt(n, 10) + " B"
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 4; m /= unit {
		div *= unit
		exp++
	}
	return strconv.FormatFloat(float64(n)/float64(div), 'f', 1, 64) + " " + string("KMGTP"[exp]) + "iB"
}
