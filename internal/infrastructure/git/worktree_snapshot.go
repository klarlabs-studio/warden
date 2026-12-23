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

// ChangeSnapshot records HEAD and the paths that differ from it, tracked and
// untracked, from one `git status --porcelain=v2 --branch`. Ignored files are
// not listed: tests write ignored output all the time (#535). Each entry
// carries git's status and the file's size, mode and modification time, so a
// write to a file that was already dirty still reads as a change, without
// reading any file's content. HEAD comes from the same call's branch header,
// so a step that commits is seen too.
func (w *Worktree) ChangeSnapshot() (domain.WorktreeSnapshot, error) {
	out, err := runRawIn(w.Dir, "status", "--porcelain=v2", "--branch", "-z", "--untracked-files=all", "--no-renames")
	if err != nil {
		return domain.WorktreeSnapshot{}, err
	}
	snap := domain.WorktreeSnapshot{Paths: map[string]domain.SnapshotEntry{}}
	for _, entry := range strings.Split(out, "\x00") {
		var xy, path string
		switch {
		case strings.HasPrefix(entry, "# branch.oid "):
			snap.Head = strings.TrimPrefix(entry, "# branch.oid ")
			continue
		case strings.HasPrefix(entry, "1 "):
			// 1 XY sub mH mI mW hH hI path
			f := strings.SplitN(entry, " ", 9)
			if len(f) < 9 {
				continue
			}
			xy, path = f[1], f[8]
		case strings.HasPrefix(entry, "u "):
			// u XY sub m1 m2 m3 mW h1 h2 h3 path
			f := strings.SplitN(entry, " ", 11)
			if len(f) < 11 {
				continue
			}
			xy, path = f[1], f[10]
		case strings.HasPrefix(entry, "? "):
			xy, path = "?", strings.TrimPrefix(entry, "? ")
		default:
			continue
		}
		snap.AddEntry(path, domain.SnapshotEntry{Tracked: xy != "?", State: xy + " " + fileStamp(filepath.Join(w.Dir, path))})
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
