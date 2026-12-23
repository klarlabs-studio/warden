//go:build unix

package userconfig

import (
	"fmt"
	"os"
	"syscall"
)

// private refuses what another user could have written: a file or directory
// owned by someone else, or writable by group or others.
func private(path string, fi os.FileInfo) error {
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s is writable by others (%v)", path, fi.Mode().Perm())
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s belongs to another user", path)
	}
	return nil
}
