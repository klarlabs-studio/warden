package domain

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// SnapshotEntry is one path git reports as differing from HEAD: tracked or
// not, and its status with the file's size, mode and modification time, so a
// file that was already dirty and is written again still reads as changed.
type SnapshotEntry struct {
	Tracked bool
	State   string
}

// WorktreeSnapshot is the worktree's changed and untracked paths (#535). Files
// .gitignore covers are not in it: tests write ignored output all the time.
type WorktreeSnapshot map[string]SnapshotEntry

// Changes lists the paths that differ between s and after, split into tracked
// and untracked, each sorted.
func (s WorktreeSnapshot) Changes(after WorktreeSnapshot) (tracked, untracked []string) {
	add := func(path string, e SnapshotEntry) {
		if e.Tracked {
			tracked = append(tracked, path)
		} else {
			untracked = append(untracked, path)
		}
	}
	for path, a := range after {
		if b, ok := s[path]; !ok || b != a {
			add(path, a)
		}
	}
	for path, b := range s {
		if _, ok := after[path]; !ok {
			add(path, b)
		}
	}
	slices.Sort(tracked)
	slices.Sort(untracked)
	return tracked, untracked
}

// parallelWriteShown bounds the paths a parallel-write message names.
const parallelWriteShown = 10

// ParallelWriteMessage says that steps sharing one worktree in a parallel
// batch changed it, so their results may depend on which ran first, and how to
// fix that. failed names steps of the batch that failed, for which the race
// may be the cause.
func ParallelWriteMessage(batch []StepName, paths []string, failed []StepName) string {
	shown := paths
	more := ""
	if len(paths) > parallelWriteShown {
		shown = paths[:parallelWriteShown]
		more = fmt.Sprintf(" and %d more", len(paths)-parallelWriteShown)
	}
	// Sorted, so the same steps give the same message in either order.
	steps := slices.Clone(batch)
	slices.Sort(steps)
	names := make([]string, len(shown))
	for i, p := range shown {
		names[i] = terminalSafe(p)
	}
	msg := fmt.Sprintf("steps %s ran in parallel in one worktree and changed %s%s, so their results may depend on which ran first",
		JoinSteps(steps), strings.Join(names, ", "), more)
	if len(failed) > 0 {
		msg += "; that may be why " + JoinSteps(failed) + " failed"
	}
	return msg + ". Fix: list the step that writes under `writes:`, or set `parallel: false`. " +
		"(Files .gitignore covers are not checked.)"
}

// terminalSafe quotes a path that holds a control or non-printable character:
// git does not quote names under -z, and the message goes to a terminal.
func terminalSafe(path string) string {
	for _, r := range path {
		if !unicode.IsPrint(r) {
			return strconv.Quote(path)
		}
	}
	return path
}
