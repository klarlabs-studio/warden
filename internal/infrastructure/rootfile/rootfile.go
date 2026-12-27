// Package rootfile opens warden's own small files under a git directory. A
// gate's step can write there too, so everything goes through an os.Root on the
// git directory, and a symlink, a pipe or anything else that is not a regular
// file or a directory is refused, never followed or waited for.
package rootfile

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// MakeDir makes the directory dir under root, unless it is there.
func MakeDir(root *os.Root, dir string) error {
	err := checkDir(root, dir)
	if errors.Is(err, fs.ErrNotExist) {
		if err := root.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		return checkDir(root, dir)
	}
	return err
}

func checkDir(root *os.Root, dir string) error {
	fi, err := root.Lstat(dir)
	if err == nil && !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	return err
}

// Open opens a regular file, or makes one, and returns its size.
func Open(root *os.Root, name string, flag int) (*os.File, int64, error) {
	fi, err := root.Lstat(name)
	if err == nil && !fi.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("%s is not a regular file", name)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, 0, err
	}
	f, err := root.OpenFile(name, flag|noWait, 0o600)
	// macOS can answer "no such file" to one of several processes that create
	// the same file at the same moment. It is there on the next try.
	for i := 0; i < 5 && flag&os.O_CREATE != 0 && errors.Is(err, fs.ErrNotExist); i++ {
		f, err = root.OpenFile(name, flag|noWait, 0o600)
	}
	if err != nil {
		return nil, 0, err
	}
	if fi, err = f.Stat(); err == nil && !fi.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", name)
	}
	if err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	return f, fi.Size(), nil
}

// Read returns the file dir/name under the directory at, of at most limit bytes.
func Read(at, dir, name string, limit int64) ([]byte, error) {
	root, err := os.OpenRoot(at)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	if err := checkDir(root, dir); err != nil {
		return nil, err
	}
	f, size, err := Open(root, filepath.Join(dir, name), os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if size > limit {
		return nil, fmt.Errorf("%s has more than %d bytes", name, limit)
	}
	return io.ReadAll(io.LimitReader(f, limit))
}

// newSuffix ends the name of a file that Replace is writing.
const newSuffix = ".new"

// sweepAge is how old such a file is when its writer is surely gone.
const sweepAge = 24 * time.Hour

// sweep removes what killed writers of dir/name left behind, as far as it can.
func sweep(root *os.Root, dir, name string) {
	d, err := root.Open(dir)
	if err != nil {
		return
	}
	defer func() { _ = d.Close() }()
	entries, err := d.ReadDir(-1)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), name+".") || !strings.HasSuffix(e.Name(), newSuffix) {
			continue
		}
		if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > sweepAge {
			_ = root.Remove(filepath.Join(dir, e.Name())) // a link is removed, not followed
		}
	}
}

// Replace puts data in place of dir/name under the directory at, in one step: a
// reader sees the old file or the new one, and of several writers the last wins.
func Replace(at, dir, name string, data []byte) error {
	root, err := os.OpenRoot(at)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := MakeDir(root, dir); err != nil {
		return err
	}
	sweep(root, dir, name)
	// A name of its own: another gate may be writing the same file.
	random := make([]byte, 8)
	if _, err := rand.Read(random); err != nil {
		return err
	}
	next := filepath.Join(dir, name+"."+hex.EncodeToString(random)+newSuffix)
	f, _, err := Open(root, next, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Rename(next, filepath.Join(dir, name))
	}
	if err != nil {
		_ = root.Remove(next)
	}
	return err
}
