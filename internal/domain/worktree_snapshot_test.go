package domain

import (
	"slices"
	"testing"
)

func TestWorktreeSnapshot_Diff(t *testing.T) {
	before := WorktreeSnapshot{Head: "h1", Paths: map[string]SnapshotEntry{
		"dirty.go":  {Tracked: true, State: " M sha-1"},
		"stays.txt": {State: "?? sha-a"},
		"gone.txt":  {State: "?? sha-b"},
	}}
	after := WorktreeSnapshot{Head: "h1", Paths: map[string]SnapshotEntry{
		"dirty.go":  {Tracked: true, State: " M sha-2"}, // written again while already dirty
		"stays.txt": {State: "?? sha-a"},
		"new.txt":   {State: "?? sha-c"},
		"a.go":      {Tracked: true, State: " M sha-d"},
	}}
	d := before.Diff(after)
	if !slices.Equal(d.Tracked, []string{"a.go", "dirty.go"}) {
		t.Errorf("tracked = %v", d.Tracked)
	}
	if !slices.Equal(d.Untracked, []string{"gone.txt", "new.txt"}) {
		t.Errorf("untracked = %v", d.Untracked)
	}
	if d.HeadMoved || d.Empty() {
		t.Errorf("head moved %t, empty %t", d.HeadMoved, d.Empty())
	}
	if d := after.Diff(after); !d.Empty() {
		t.Errorf("an unchanged snapshot reports changes: %+v", d)
	}
	// A step that commits leaves the paths as they were but moves HEAD.
	committed := WorktreeSnapshot{Head: "h2", Paths: after.Paths}
	if d := after.Diff(committed); !d.HeadMoved || d.Empty() {
		t.Errorf("a commit was not seen: %+v", d)
	}
}

func TestParallelWriteMessage(t *testing.T) {
	paths := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"}
	got := ParallelWriteMessage([]StepName{"test", "lint"}, SnapshotDiff{Untracked: paths}, nil)
	for _, want := range []string{"lint, test", "a, b", "and 2 more", "writes:", "parallel: false", ".gitignore"} {
		if !contains(got, want) {
			t.Errorf("message lacks %q: %s", want, got)
		}
	}
	if got != ParallelWriteMessage([]StepName{"lint", "test"}, SnapshotDiff{Untracked: paths}, nil) {
		t.Errorf("the message depends on the batch's order")
	}
	if contains(got, "k,") {
		t.Errorf("message lists more than ten paths: %s", got)
	}
	failed := ParallelWriteMessage([]StepName{"lint", "test"}, SnapshotDiff{Untracked: []string{"state.txt"}}, []StepName{"test"})
	if !contains(failed, "may be why test failed") {
		t.Errorf("no hint beside the failure: %s", failed)
	}
	moved := ParallelWriteMessage([]StepName{"lint", "test"}, SnapshotDiff{HeadMoved: true}, nil)
	if !contains(moved, "moved HEAD") || !contains(moved, "lint, test") {
		t.Errorf("a commit is not named: %s", moved)
	}
}

// Paths come from the repository and go to a terminal: a name with a control
// character, or that is not valid UTF-8, is quoted.
func TestParallelWriteMessage_QuotesWhatATerminalWouldInterpret(t *testing.T) {
	got := ParallelWriteMessage([]StepName{"lint", "test"}, SnapshotDiff{Untracked: []string{"plain.txt", "evil\x1b[2Jname", "bad\xffbyte"}}, nil)
	if contains(got, "\x1b") || contains(got, "\xff") {
		t.Errorf("a raw byte reached the message: %q", got)
	}
	for _, want := range []string{`"evil\x1b[2Jname"`, `"bad\xffbyte"`, "plain.txt"} {
		if !contains(got, want) {
			t.Errorf("message lacks %s: %s", want, got)
		}
	}
	if contains(got, `"plain.txt"`) {
		t.Errorf("a plain name was quoted: %s", got)
	}
}
