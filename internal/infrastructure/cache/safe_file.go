package cache

import (
	"errors"
	"os"
	"path/filepath"
)

var errNotRegular = errors.New("cache: not a regular file")

// openRegular opens path for reading only when it is a regular file: a
// symbolic link is not followed and a named pipe is not waited on (on Unix
// the open itself refuses both). The file opened must be the one inspected,
// so a swap between the two is refused too. A cache entry that is anything
// else is a miss.
func openRegular(path string) (*os.File, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, errNotRegular
	}
	f, err := os.OpenFile(path, os.O_RDONLY|noFollowNonBlock, 0)
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil || !after.Mode().IsRegular() || !os.SameFile(before, after) {
		_ = f.Close()
		return nil, errNotRegular
	}
	return f, nil
}

// realDir creates dir if needed and refuses to write into it when it, or
// its parent, is a symbolic link or not a directory: a cache write must stay
// inside the repository's git directory.
func realDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, d := range []string{filepath.Dir(dir), dir} {
		fi, err := os.Lstat(d)
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return errNotRegular
		}
	}
	return nil
}
