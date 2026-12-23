package domain

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// SnapshotEntry is one path git reports as differing from HEAD: tracked or
// not, and its status with the file's size, mode and modification time, so a
// file that was already dirty and is written again still reads as changed.
type SnapshotEntry struct {
	Tracked bool
	State   string
}

// WorktreeSnapshot is the worktree's HEAD and its changed and untracked paths
// (#535). Files .gitignore covers are not in it: tests write ignored output
// all the time. HEAD is in it so a step that commits is seen too: a commit
// leaves no dirty path behind.
type WorktreeSnapshot struct {
	Head  string
	Paths map[string]SnapshotEntry
}

// SnapshotDiff is what changed between two snapshots: the paths, split into
// tracked and untracked and each sorted, and whether HEAD moved.
type SnapshotDiff struct {
	Tracked   []string
	Untracked []string
	HeadMoved bool
}

// Empty reports whether nothing changed.
func (d SnapshotDiff) Empty() bool {
	return !d.HeadMoved && len(d.Tracked)+len(d.Untracked) == 0
}

// Diff compares s with after.
func (s WorktreeSnapshot) Diff(after WorktreeSnapshot) SnapshotDiff {
	var d SnapshotDiff
	add := func(path string, e SnapshotEntry) {
		if e.Tracked {
			d.Tracked = append(d.Tracked, path)
		} else {
			d.Untracked = append(d.Untracked, path)
		}
	}
	for path, a := range after.Paths {
		if b, ok := s.Paths[path]; !ok || b != a {
			add(path, a)
		}
	}
	for path, b := range s.Paths {
		if _, ok := after.Paths[path]; !ok {
			add(path, b)
		}
	}
	slices.Sort(d.Tracked)
	slices.Sort(d.Untracked)
	d.HeadMoved = s.Head != after.Head
	return d
}

// AddEntry records path, merging with an entry git already listed for it:
// after `git rm --cached` git lists a path both as deleted from the index and
// as untracked, and the tracked side wins.
func (s *WorktreeSnapshot) AddEntry(path string, e SnapshotEntry) {
	if s.Paths == nil {
		s.Paths = map[string]SnapshotEntry{}
	}
	if prev, ok := s.Paths[path]; ok {
		states := []string{prev.State, e.State}
		slices.Sort(states)
		e = SnapshotEntry{Tracked: prev.Tracked || e.Tracked, State: strings.Join(states, " | ")}
	}
	s.Paths[path] = e
}

// parallelWriteShown bounds the paths a parallel-write message names.
const parallelWriteShown = 10

// ParallelWriteMessage says that steps sharing one worktree in a parallel
// batch changed it, so their results may depend on which ran first, and how to
// fix that. failed names steps of the batch that failed, for which the race
// may be the cause.
func ParallelWriteMessage(batch []StepName, d SnapshotDiff, failed []StepName) string {
	paths := append(slices.Clone(d.Tracked), d.Untracked...)
	slices.Sort(paths)
	shown := paths
	more := ""
	if len(paths) > parallelWriteShown {
		shown = paths[:parallelWriteShown]
		more = fmt.Sprintf(" and %d more", len(paths)-parallelWriteShown)
	}
	names := make([]string, len(shown))
	for i, p := range shown {
		names[i] = terminalSafe(p)
	}
	var what []string
	if len(names) > 0 {
		what = append(what, "changed "+strings.Join(names, ", ")+more)
	}
	if d.HeadMoved {
		what = append(what, "moved HEAD (a step committed)")
	}
	// Sorted, so the same steps give the same message in either order.
	steps := slices.Clone(batch)
	slices.Sort(steps)
	msg := fmt.Sprintf("steps %s ran in parallel in one worktree and %s, so their results may depend on which ran first",
		JoinSteps(steps), strings.Join(what, " and "))
	if len(failed) > 0 {
		msg += "; that may be why " + JoinSteps(failed) + " failed"
	}
	return msg + ". Fix: list the step that writes under `writes:`, or set `parallel: false`. " +
		"(Files .gitignore covers are not checked.)"
}

// terminalSafe quotes a path that holds a control or non-printable character,
// or is not valid UTF-8:
// git does not quote names under -z, and the message goes to a terminal.
func terminalSafe(path string) string {
	// Invalid UTF-8 ranges as a printable replacement rune, so it is checked
	// apart: its raw bytes would still reach the terminal.
	if !utf8.ValidString(path) {
		return strconv.Quote(path)
	}
	for _, r := range path {
		if !unicode.IsPrint(r) {
			return strconv.Quote(path)
		}
	}
	return path
}
