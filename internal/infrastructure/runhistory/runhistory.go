// Package runhistory keeps one line per gate run in an owner-only file under
// the clone's git dir (#562), the one all its worktrees share. Up to 0.57 each
// linked worktree had a file of its own (#589); those are still read.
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
	"go.klarlabs.de/warden/internal/infrastructure/rootfile"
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
	if err := rootfile.MakeDir(root, dir); err != nil {
		return err
	}
	locked, release := tryLock(root)
	defer release()

	f, size, err := rootfile.Open(root, file, os.O_RDWR|os.O_APPEND|os.O_CREATE)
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
	return readIn(root)
}

func readIn(root *os.Root) (entries []domain.HistoryEntry, unread int, err error) {
	f, _, err := rootfile.Open(root, file, os.O_RDONLY)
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

// gitDirs are the git dirs that can hold a history of the clone whose shared
// git dir is root, relative to it, that one first. An error means that there can
// be more.
func gitDirs(root *os.Root) ([]string, error) {
	dirs := []string{"."}
	const worktrees = "worktrees"
	fi, err := root.Lstat(worktrees)
	if errors.Is(err, fs.ErrNotExist) {
		return dirs, nil // no linked worktrees
	}
	if err == nil && !fi.IsDir() {
		err = fmt.Errorf("%s is not a folder", worktrees)
	}
	if err != nil {
		return dirs, err
	}
	list, err := root.OpenRoot(worktrees) // unlike Open, it waits for no pipe
	if err != nil {
		return dirs, err
	}
	defer func() { _ = list.Close() }()
	entries, err := fs.ReadDir(list.FS(), ".") // sorted
	for _, e := range entries {
		if e.IsDir() { // never through a link
			dirs = append(dirs, filepath.Join(worktrees, e.Name()))
		}
	}
	return dirs, err
}

// ReadClone is Read for the whole clone. A worktree's old file that cannot be
// read counts as one line that was not understood. The entries are good also with
// an error, which says that there can be more.
func ReadClone(common string) (entries []domain.HistoryEntry, unread int, err error) {
	err = eachGitDir(common, func(gitDir *os.Root, own bool, err error) error {
		var more []domain.HistoryEntry
		var bad int
		if err == nil {
			more, bad, err = readIn(gitDir)
		}
		if err != nil && !own {
			bad, err = 1, nil
		}
		entries, unread = append(entries, more...), unread+bad
		return err
	})
	return entries, unread, err
}

// CleanClone is Clean for the whole clone.
func CleanClone(common string) (removed bool, err error) {
	err = eachGitDir(common, func(gitDir *os.Root, _ bool, err error) error {
		if err != nil {
			return err
		}
		one, err := cleanIn(gitDir)
		removed = removed || one
		return err
	})
	return removed, err
}

// eachGitDir calls do with each of the clone's git dirs, the shared one first.
// All are opened from that one, so none can lead out of it. err says why one
// cannot be opened.
func eachGitDir(common string, do func(gitDir *os.Root, own bool, err error) error) error {
	root, err := os.OpenRoot(common)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	dirs, err := gitDirs(root)
	errs := []error{err}
	for _, dir := range dirs {
		gitDir, err := root.OpenRoot(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue // pruned meanwhile
		}
		errs = append(errs, do(gitDir, dir == ".", err))
		if err == nil {
			_ = gitDir.Close()
		}
	}
	return errors.Join(errs...)
}

// Clean removes the history and reports whether there was one.
func Clean(gitDir string) (bool, error) {
	root, err := os.OpenRoot(gitDir)
	if err != nil {
		return false, err
	}
	defer func() { _ = root.Close() }()
	return cleanIn(root)
}

func cleanIn(root *os.Root) (bool, error) {
	fi, err := root.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !fi.IsDir() {
		return false, fmt.Errorf("%s is not a directory", filepath.Join(root.Name(), dir))
	}
	err = root.Remove(file) // a link is removed, never followed
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func tryLock(root *os.Root) (locked bool, release func()) {
	f, _, err := rootfile.Open(root, lockFile, os.O_RDWR|os.O_CREATE)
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
