//go:build !(darwin || linux || freebsd || netbsd || openbsd || dragonfly || windows)

package filelock

import (
	"errors"
	"os"
)

// errUnsupported means this platform has no file lock warden can take, so
// what needs one is never safe and is skipped.
var errUnsupported = errors.New("file locking is not supported on this platform")

// A platform without a file lock warden knows how to take can share the build
// cache but never remove it: without the lock nothing can tell a busy cache
// from an idle one. Such a cache stays unbounded.

// Shared takes a shared lock on f and waits for it.
func Shared(*os.File) error { return nil }

// TryExclusive takes an exclusive lock on f if nobody holds one, and never
// waits.
func TryExclusive(*os.File) (bool, error) { return false, errUnsupported }

// Unlock releases f's lock. Closing f does too.
func Unlock(*os.File) error { return nil }
