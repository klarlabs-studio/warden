//go:build unix

package userconfig

import (
	"fmt"
	"os"
	"syscall"
)

// openNoWait opens a pipe without waiting for its other end.
const openNoWait = syscall.O_NONBLOCK

// private refuses what another user could have written: a file or directory
// owned by someone else, or writable by group or others. fix says what to do.
func private(path string, fi os.FileInfo) (fix string, err error) {
	if fi.Mode().Perm()&0o022 != 0 {
		return "chmod go-w " + shellQuote(path), fmt.Errorf("%s is writable by others (%v)", path, fi.Mode().Perm())
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return "replace it with one that you create yourself", fmt.Errorf("%s belongs to another user", path)
	}
	return "", nil
}
