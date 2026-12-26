// Package runhistory keeps one line per gate run in an owner-only file under
// the clone's git dir (#562).
//
// A gate step runs arbitrary commands and can write to .git/warden, so, like
// steplogs, all access goes through an os.Root on the git dir, and a symlink
// or anything but a regular file in the way is refused. Nothing in warden
// decides by what is read here.
package runhistory

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/filelock"
)

const (
	// maxBytes is the size at which the file is shortened to its newest
	// keepBytes, about 1,500 runs.
	maxBytes  = 1 << 20
	keepBytes = maxBytes * 3 / 4
	// refuseBytes bounds a file nobody can shorten, because another process
	// holds the lock for ever.
	refuseBytes = 4 * maxBytes
)

var (
	dir      = "warden"
	file     = filepath.Join(dir, "history.jsonl")
	lockFile = filepath.Join(dir, "history.lock")
	tempFile = filepath.Join(dir, "history.jsonl.new")
)

// Path is where the clone whose git dir is gitDir keeps its history.
func Path(gitDir string) string { return filepath.Join(gitDir, file) }

// Append adds e. It never waits for another process: the lock is tried once,
// and without it the line is added and the file is left as long as it is. A
// line added that way while another process shortens the file can be lost.
func Append(gitDir string, e *domain.HistoryEntry) error {
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(gitDir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := makeDir(root); err != nil {
		return err
	}
	locked, release := tryLock(root)
	defer release()

	f, size, err := open(root, file, os.O_RDWR|os.O_APPEND|os.O_CREATE)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if !locked && size > refuseBytes {
		return fmt.Errorf("%s is too large, and another process holds its lock", file)
	}
	// A process that died while writing leaves half a line; it must not take
	// this one with it.
	if last := make([]byte, 1); size > 0 {
		if _, err := f.ReadAt(last, size-1); err == nil && last[0] != '\n' {
			line = append([]byte{'\n'}, line...)
		}
	}
	line = append(line, '\n')
	if _, err := f.Write(line); err != nil {
		return err
	}
	if locked && size+int64(len(line)) > maxBytes {
		return shorten(root, f)
	}
	return nil
}

// Read returns the entries of the clone whose git dir is gitDir, and how many
// lines were not understood. No file is no entries.
func Read(gitDir string) (entries []domain.HistoryEntry, unread int, err error) {
	root, err := os.OpenRoot(gitDir)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = root.Close() }()
	f, _, err := open(root, file, os.O_RDONLY)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, 2*refuseBytes))
	if err != nil {
		return nil, 0, err
	}
	for line := range bytes.Lines(data) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var e domain.HistoryEntry
		if json.Unmarshal(line, &e) != nil || e.Schema != domain.HistorySchema || e.At.IsZero() {
			unread++
			continue
		}
		entries = append(entries, e)
	}
	return entries, unread, nil
}

// Clean removes the history and reports whether there was one.
func Clean(gitDir string) (bool, error) {
	root, err := os.OpenRoot(gitDir)
	if err != nil {
		return false, err
	}
	defer func() { _ = root.Close() }()
	fi, err := root.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !fi.IsDir() {
		return false, fmt.Errorf("%s is not a directory", filepath.Join(gitDir, dir))
	}
	err = root.Remove(file) // a link is removed, never followed
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func makeDir(root *os.Root) error {
	fi, err := root.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := root.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		return nil
	case err != nil:
		return err
	case !fi.IsDir():
		return fmt.Errorf("%s is not a directory", dir)
	}
	return nil
}

// open opens a regular file, or makes one, and returns its size.
func open(root *os.Root, name string, flag int) (*os.File, int64, error) {
	fi, err := root.Lstat(name)
	if err == nil && !fi.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("%s is not a regular file", name)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, 0, err
	}
	f, err := root.OpenFile(name, flag, 0o600)
	// macOS can answer "no such file" to one of several processes that create
	// the same file at the same moment. It is there on the next try.
	for i := 0; i < 5 && flag&os.O_CREATE != 0 && errors.Is(err, fs.ErrNotExist); i++ {
		f, err = root.OpenFile(name, flag, 0o600)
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

func tryLock(root *os.Root) (locked bool, release func()) {
	f, _, err := open(root, lockFile, os.O_RDWR|os.O_CREATE)
	if err != nil {
		return false, func() {}
	}
	locked, err = filelock.TryExclusive(f)
	return locked && err == nil, func() { _ = f.Close() } // closing releases it
}

// shorten replaces the file by its newest whole lines. The caller holds the
// lock.
func shorten(root *os.Root, f *os.File) error {
	data, err := io.ReadAll(io.NewSectionReader(f, 0, 2*refuseBytes))
	if err != nil {
		return err
	}
	if len(data) > keepBytes {
		data = data[len(data)-keepBytes:]
		data = data[bytes.IndexByte(data, '\n')+1:]
	}
	if err := root.Remove(tempFile); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	out, err := root.OpenFile(tempFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = out.Write(data)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Rename(tempFile, file)
	}
	if err != nil {
		_ = root.Remove(tempFile)
	}
	return err
}
