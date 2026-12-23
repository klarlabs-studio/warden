package git

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"go.klarlabs.de/warden/internal/domain"
)

// ChangeSnapshot lists the paths that differ from HEAD, tracked and untracked,
// from one `git status`. Ignored files are not listed: tests write ignored
// output all the time (#535). Each entry carries git's status and the file's
// size, mode and modification time, so a write to a file that was already
// dirty still reads as a change, without reading any file's content.
func (w *Worktree) ChangeSnapshot() (domain.WorktreeSnapshot, error) {
	out, err := runRawIn(w.Dir, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames")
	if err != nil {
		return nil, err
	}
	snap := domain.WorktreeSnapshot{}
	for _, entry := range strings.Split(out, "\x00") {
		if len(entry) < 4 {
			continue
		}
		xy, path := entry[:2], entry[3:]
		snap[path] = domain.SnapshotEntry{Tracked: xy != "??", State: xy + " " + fileStamp(filepath.Join(w.Dir, path))}
	}
	return snap, nil
}

// fileStamp is what a write to path changes: its size, mode and modification
// time, or "absent" when it is gone.
func fileStamp(path string) string {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "absent"
	}
	if err != nil {
		return "unreadable"
	}
	return fmt.Sprintf("%d %s %d", info.Size(), info.Mode(), info.ModTime().UnixNano())
}
