package cli

import (
	"os/exec"
	"strings"
	"testing"
)

// newerNote is a note as a later warden may write it: a signed envelope
// instead of a run record.
const newerNote = `{"payloadType":"application/vnd.in-toto+json","payload":"e30=","signatures":[{"keyid":"0123456789abcdef","sig":"AAAA"}]}`

func gitHere(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A note this warden cannot read is not a bad note. Every command says what it
// is and what to do, and none accepts it.
func TestNewerNote_IsNamedAndRefused(t *testing.T) {
	_, head, _ := notedRepo(t)
	gitHere(t, "commit", "--allow-empty", "-m", "gated by a newer warden")
	next := gitHere(t, "rev-parse", "HEAD")
	gitHere(t, "notes", "--ref=warden", "add", "-m", newerNote, next)

	const says = "newer format"
	for _, args := range [][]string{
		{"verify"},
		{"verify", "--key", "0123456789abcdef"},
		{"verify", "--require-signed"},
		{"verify", "--json"},
		{"verify", "--range", head + ".." + next},
		{"why"},
		{"attest"},
		{"attest", "--sign"},
		{"attest", "--predicate", "vsa"},
	} {
		code, out, errb := run(args...)
		if both := out + errb; code != 1 || !strings.Contains(both, says) || !strings.Contains(both, "upgrade warden") {
			t.Errorf("%v: exit %d, want 1 and a word on the %s\n%s", args, code, says, both)
		}
	}
	for _, args := range [][]string{{"doctor"}, {"audit"}, {"audit", "--format", "md"}, {"evidence"}} {
		_, out, errb := run(args...)
		if !strings.Contains(out+errb, says) || !strings.Contains(out+errb, "upgrade warden") {
			t.Errorf("%v does not name the %s:\n%s%s", args, says, out, errb)
		}
	}
}

// Commits below such a note may lie in its push span, which this warden cannot
// read. They are not called a bypass.
func TestNewerNote_DoesNotMakeItsSpanABypass(t *testing.T) {
	notedRepo(t)
	if code, _, errb := run("init", "--pin", testPin, "--re-adopt"); code != 0 {
		t.Fatalf("init: %s", errb)
	}
	remote := t.TempDir()
	gitHere(t, "init", "-q", "--bare", remote)
	gitHere(t, "remote", "add", "origin", remote)
	gitHere(t, "commit", "--no-verify", "--allow-empty", "-m", "first of the push")
	gitHere(t, "commit", "--no-verify", "--allow-empty", "-m", "tip of the push")
	gitHere(t, "notes", "--ref=warden", "add", "-m", newerNote, "HEAD")
	gitHere(t, "push", "-q", "--no-verify", "origin", "HEAD:main")
	_, out, _ := run("audit", "--format", "md")
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "first of the push") && strings.Contains(strings.ToLower(line), "bypass") {
			t.Errorf("called a bypass: %s", line)
		}
	}
	_, out, _ = run("evidence")
	if strings.Contains(out, "too old to record a push span,") {
		t.Errorf("evidence says the newer warden was too old:\n%s", out)
	}
}

// No command replaces a note it cannot read: it may be the only proof.
func TestNewerNote_IsNeverReplaced(t *testing.T) {
	_, head, _ := notedRepo(t)
	gitHere(t, "notes", "--ref=warden", "add", "-f", "-m", newerNote, head)
	for _, args := range [][]string{
		{"run", "pre-push", "--attest-only"},
		{"attest-external", "--checks", "lint", "--provider", "github-actions", "--run-id", "1", "--repository", "a/b"},
		{"reattest"},
	} {
		code, out, errb := run(args...)
		if got := gitHere(t, "notes", "--ref=warden", "show", head); got != newerNote {
			t.Fatalf("%v replaced the note:\n%s", args, got)
		}
		if code == 0 {
			t.Errorf("%v: exit 0, and no note was written\n%s%s", args, out, errb)
		}
	}
	_, out, errb := run("run", "pre-push", "--attest-only")
	if both := out + errb; !strings.Contains(both, "upgrade warden") || strings.Contains(both, "bypass") {
		t.Errorf("the gate does not say why it kept the note:\n%s", both)
	}
}
