//go:build windows

package userconfig

import "os"

// private: the per-user config directory is the user's own profile on
// Windows, which other users cannot write; POSIX modes say nothing there.
func private(string, os.FileInfo) (fix string, err error) { return "", nil }
