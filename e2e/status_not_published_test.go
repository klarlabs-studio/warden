package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeToken is what a failing gh might echo back. It must never reach the
// machine-readable status line.
const fakeToken = "ghp_e2eFAKEtoken0123456789"

// statusLines returns the lines that start with "warden: status=".
func statusLines(out string) []string {
	var got []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "warden: status=") {
			got = append(got, l)
		}
	}
	return got
}

// failingGH puts a gh first on PATH that records its arguments and refuses
// every status post, echoing a token the way a confused forge client might.
func failingGH(t *testing.T, log string) []string {
	t.Helper()
	bin := t.TempDir()
	stub := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"" + log + "\"\n" +
		"case \"$*\" in *statuses*) echo 'gh: Bad credentials " + fakeToken + " (HTTP 401)' >&2; exit 1;; esac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	return []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")}
}

// ADR 0015 §1: a passing gate whose warden/gate post fails says so on one
// machine-readable line, with a fixed reason and nothing the forge said, and
// exits exactly as a passing gate whose status landed.
func TestGoldenFleet_AFailedStatusPostIsReportedNotHidden(t *testing.T) {
	t.Parallel()
	s := newStatusRepo(t)

	// A status that lands: no status line.
	outOK, codeOK := s.wardenEnv(s.env(s.withGH...), "run", "pre-push")
	if codeOK != 0 && codeOK != 3 {
		t.Fatalf("the gate must pass:\n%s", outOK)
	}
	if got := s.statuses(); len(got) != 1 || !strings.HasPrefix(got[0], "success ") {
		t.Fatalf("a passing gate posted %v, want one success\n%s", got, outOK)
	}
	if l := statusLines(outOK); len(l) != 0 {
		t.Fatalf("a posted status must print no status line: %v", l)
	}
	s.git("push", "-q", "--no-verify", "origin", "main")

	// The next commit's post fails.
	s.change(map[string]string{"apps/api/index.ts": "export const api = 2;\n"}, "api change")
	head := s.revParse("HEAD")
	ghLog := filepath.Join(t.TempDir(), "gh.log")
	out, code := s.wardenEnv(s.env(failingGH(t, ghLog)...), "run", "pre-push")
	if code != codeOK {
		t.Fatalf("a failed status post changed the exit code: %d, a landed one exits %d\n%s", code, codeOK, out)
	}
	asked, err := os.ReadFile(ghLog)
	if err != nil || !strings.Contains(string(asked), "/statuses/"+head) {
		t.Fatalf("warden must have tried to post the status for %s; gh saw:\n%s", head, asked)
	}
	// What it left behind: the note is on the remote, so only the status is missing.
	if err := exec.Command("git", "-C", s.dir, "fetch", "-q", "origin", "refs/notes/warden:refs/notes/e2e-remote").Run(); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("git", "-C", s.dir, "notes", "--ref=e2e-remote", "show", head).Run(); err != nil {
		t.Fatalf("the note for %s must be on the remote: %v\n%s", head, err, out)
	}
	lines := statusLines(out)
	if len(lines) != 1 || lines[0] != "warden: status=not-published reason=post-failed" {
		t.Fatalf("status lines %q, want exactly the not-published line\n%s", lines, out)
	}
	if !strings.Contains(out, "commit status was NOT published") {
		t.Errorf("the human warning must stay beside the line:\n%s", out)
	}
}

// No status is meant to be posted: no status line, whatever the forge does.
func TestGoldenFleet_NoStatusLineWhenStatusIsOff(t *testing.T) {
	t.Parallel()
	s := &scopeRepo{execRepo: newExecRepo(t, execConfig), cfgDir: t.TempDir()}
	ghLog := filepath.Join(t.TempDir(), "gh.log")
	out, code := s.wardenEnv(s.env(failingGH(t, ghLog)...), "run", "pre-push")
	if code != 0 && code != 3 {
		t.Fatalf("the gate must pass:\n%s", out)
	}
	if l := statusLines(out); len(l) != 0 {
		t.Fatalf("status is off, yet: %v\n%s", l, out)
	}
	if asked, _ := os.ReadFile(ghLog); strings.Contains(string(asked), "/statuses/") {
		t.Fatalf("status is off, yet warden posted one:\n%s", asked)
	}
}
