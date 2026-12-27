package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// ADR 0014 rows 2 and 9, built to a known shape: a gated three-commit push
// whose tip note is then edited after it was signed. The right answer exists
// independently of warden: the tip's note is not evidence any more, and the two
// commits below it were published by a push whose only record fails. That is
// one defective note and two commits that are unverified, none of them
// covered, none of them a bypass. `verify` has always refused such a note;
// doctor and fleet must now say the same.
func TestGoldenFleet_AnEditedSignedNoteIsDefectiveAndCoversNothing(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.adopt()
	g.commit("first of three")
	g.commit("second of three")
	g.commit("third of three")
	g.gate()
	tip := g.revParse("HEAD")

	// Before the edit the shape is the ordinary one, so the edit is what moves it.
	if got := g.classify(); got.Defective != 0 || got.Untrusted != 0 || got.Covered < 2 {
		t.Fatalf("fixture: the gated push must read as clean before the edit: %+v", got)
	}

	show := exec.Command("git", "notes", "--ref=warden", "show", tip)
	show.Dir = g.dir
	note, err := show.Output()
	if err != nil {
		t.Fatalf("read the tip note: %v", err)
	}
	runID := regexp.MustCompile(`("run_id":\s*")([^"]+)(")`)
	if !runID.Match(note) {
		t.Fatalf("fixture: no run_id in the note:\n%s", note)
	}
	edited := runID.ReplaceAll(note, []byte("${1}${2}-edited${3}"))
	path := filepath.Join(t.TempDir(), "edited.json")
	if err := os.WriteFile(path, edited, 0o600); err != nil {
		t.Fatal(err)
	}
	g.git("notes", "--ref=warden", "add", "-f", "-F", path, tip)
	// Publish the edit as well, so doctor's notes sync cannot restore the original.
	g.git("push", "--no-verify", "origin", "refs/notes/warden:refs/notes/warden")

	got := g.classify()
	if got.Defective != 1 {
		t.Errorf("defective = %d, want 1: the tip's signature no longer verifies (%+v)", got.Defective, got)
	}
	if got.Untrusted != 2 || got.Covered != 0 {
		t.Errorf("untrusted = %d, covered = %d; want 2 and 0: a span whose note fails covers nothing (%+v)", got.Untrusted, got.Covered, got)
	}
	if got.Bypassed != 0 {
		t.Errorf("bypassed = %d, want 0: a push record claims every commit, even if its proof fails (%+v)", got.Bypassed, got)
	}
	sum := got.Verified + got.Covered + got.Affected + got.NotRechecked + got.Bypassed + got.Reattestable +
		got.Unattributable + got.Unpushed + got.Defective + got.Untrusted
	if sum != got.Commits {
		t.Errorf("buckets sum to %d but there are %d commits (%+v)", sum, got.Commits, got)
	}

	out, code := g.warden("doctor", "--ci")
	if code != 3 {
		t.Errorf("doctor --ci exited %d, want 3 (drift)\n%s", code, out)
	}
	for _, want := range []string{"SIGNATURE INVALID", "whose note fails: signature does not verify"} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor output missing %q:\n%s", want, out)
		}
	}

	// The surface this aligns with: verify refuses the edited note.
	if out, code := g.warden("verify", "--commit", tip); code == 0 {
		t.Errorf("verify accepted an edited note:\n%s", out)
	}
}
