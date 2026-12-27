//go:build windows

package userconfig

import "os"

// openNoWait: no path in a folder leads to a pipe on Windows.
const openNoWait = 0

// private: the per-user config directory is the user's own profile on
// Windows, which other users cannot write; POSIX modes say nothing there.
func private(string, os.FileInfo) (fix string, err error) { return "", nil }
