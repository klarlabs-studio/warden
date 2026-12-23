package domain

import (
	"slices"
	"testing"
)

func TestWorktreeSnapshot_Changes(t *testing.T) {
	before := WorktreeSnapshot{
		"dirty.go":  {Tracked: true, State: " M sha-1"},
		"stays.txt": {State: "?? sha-a"},
		"gone.txt":  {State: "?? sha-b"},
	}
	after := WorktreeSnapshot{
		"dirty.go":  {Tracked: true, State: " M sha-2"}, // written again while already dirty
		"stays.txt": {State: "?? sha-a"},
		"new.txt":   {State: "?? sha-c"},
		"a.go":      {Tracked: true, State: " M sha-d"},
	}
	tracked, untracked := before.Changes(after)
	if !slices.Equal(tracked, []string{"a.go", "dirty.go"}) {
		t.Errorf("tracked = %v", tracked)
	}
	if !slices.Equal(untracked, []string{"gone.txt", "new.txt"}) {
		t.Errorf("untracked = %v", untracked)
	}
	if tr, un := after.Changes(after); len(tr)+len(un) != 0 {
		t.Errorf("an unchanged snapshot reports changes: %v %v", tr, un)
	}
}

func TestParallelWriteMessage(t *testing.T) {
	paths := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"}
	got := ParallelWriteMessage([]StepName{"test", "lint"}, paths, nil)
	for _, want := range []string{"lint, test", "a, b", "and 2 more", "writes:", "parallel: false", ".gitignore"} {
		if !contains(got, want) {
			t.Errorf("message lacks %q: %s", want, got)
		}
	}
	if contains(got, "k,") {
		t.Errorf("message lists more than ten paths: %s", got)
	}
	if got != ParallelWriteMessage([]StepName{"lint", "test"}, paths, nil) {
		t.Errorf("the message depends on the batch's order")
	}
	failed := ParallelWriteMessage([]StepName{"lint", "test"}, []string{"state.txt"}, []StepName{"test"})
	if !contains(failed, "may be why test failed") {
		t.Errorf("no hint beside the failure: %s", failed)
	}
}

// Paths come from the repository and go to a terminal: a name with a control
// character is quoted, so it cannot rewrite the developer's screen.
func TestParallelWriteMessage_QuotesControlCharacters(t *testing.T) {
	got := ParallelWriteMessage([]StepName{"lint", "test"}, []string{"plain.txt", "evil\x1b[2Jname"}, nil)
	if contains(got, "\x1b") {
		t.Errorf("a raw escape reached the message: %q", got)
	}
	if !contains(got, `"evil\x1b[2Jname"`) || !contains(got, "plain.txt") || contains(got, `"plain.txt"`) {
		t.Errorf("quoting is wrong: %s", got)
	}
}
