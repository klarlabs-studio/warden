package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Two machines can attest one merge commit: a box gates it while a developer's
// machine re-attests it. The full gate's note wins on the remote. The clone
// whose own note is only a re-attestation has to take it, or every later gate
// there ends with exit 4.

const raceConfig = "hooks: { pre_push: true }\nsteps: { pre_push: [lint, msg] }\ntrusted_keys: [\"{{KEY}}\"]\n" +
	"commands:\n  lint: \"true\"\n  msg: \"git log -1 --format=%s | grep -q . && if [ -e '{{RACE}}' ]; then sh '{{RACE}}'; fi\"\nrules: []\n"

// gitOut is git's output in the repository, trimmed.
func (s *squashRepo) gitOut(args ...string) string {
	s.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = s.dir
	out, err := cmd.Output()
	if err != nil {
		s.t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// raceRepo is a squash repo whose msg step runs the returned file, once it is
// there, and a second clone of its remote: the box.
func raceRepo(t *testing.T) (s *squashRepo, squash, race, box string) {
	t.Helper()
	race = filepath.Join(t.TempDir(), "race.sh")
	s, _, squash = newSquashRepoWith(t, strings.ReplaceAll(raceConfig, "{{RACE}}", race), "feat: squashed",
		[]string{"--proof-key", "tree", "--runner", "mac"})
	box = filepath.Join(t.TempDir(), "box")
	s.git("clone", "-q", s.gitOut("remote", "get-url", "origin"), box)
	for _, kv := range [][]string{{"user.name", "box"}, {"user.email", "box"}} {
		if out, err := exec.Command("git", "-C", box, "config", kv[0], kv[1]).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	return s, squash, race, box
}

// gateIn runs the box's gate on its HEAD, signed by the key in keyDir, which
// publishes its note.
func (s *squashRepo) gateIn(box, keyDir string) {
	s.t.Helper()
	cmd := exec.Command(wardenBin, "run", "pre-push", "--attest-only")
	cmd.Dir, cmd.Env = box, append(hookEnv(), "WARDEN_CONFIG_DIR="+keyDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		s.t.Fatalf("the box's gate: %v\n%s", err, out)
	}
}

// remoteNote is the id of rev's note on the remote.
func (s *squashRepo) remoteNote(rev string) string {
	s.t.Helper()
	out, err := exec.Command("git", "-C", s.gitOut("remote", "get-url", "origin"), "notes", "--ref=warden", "list", rev).Output()
	if err != nil {
		s.t.Fatalf("the remote's note of %s: %v", rev, err)
	}
	return strings.TrimSpace(string(out))
}

func TestGoldenFleet_AReattestationYieldsToTheRemotesGate(t *testing.T) {
	t.Parallel()
	s, squash, _, box := raceRepo(t)
	if out, code := s.run("reattest", "--commit", squash, "--runner", "mac"); code != 0 {
		t.Fatalf("reattest: %d\n%s", code, out)
	}
	mine := s.gitOut("notes", "--ref=warden", "list", squash)
	s.gateIn(box, s.keyDir)
	theirs := s.remoteNote(squash)

	// The next gate on this machine publishes its note, and says what it did.
	s.git("commit", "--allow-empty", "--no-verify", "-q", "-m", "feat: next")
	out, code := s.run("run", "pre-push", "--attest-only")
	if code != 0 || !strings.Contains(out, mine) || !strings.Contains(out, "re-attestation") {
		t.Fatalf("the next gate: %d, want 0 and the replaced note %s named\n%s", code, mine, out)
	}
	if got := s.gitOut("notes", "--ref=warden", "list", squash); got != theirs || s.remoteNote(squash) != theirs {
		t.Errorf("the squash carries %s here, want the box's note %s", got, theirs)
	}
	if s.remoteNote("HEAD") == "" || s.remoteNote(s.revParse("HEAD")) != s.gitOut("notes", "--ref=warden", "list", "HEAD") {
		t.Error("the new note did not reach the remote")
	}
	// Nothing is lost: the replaced note is still in the history of the notes.
	if out := s.gitOut("cat-file", "-t", mine); out != "blob" {
		t.Errorf("the replaced note is gone: %s", out)
	}
}

// The box is done while the re-run is still going: warden must not say that
// it pushed a note which is not the one on the remote.
func TestGoldenFleet_AReattestationDoesNotClaimTheRemotesNote(t *testing.T) {
	t.Parallel()
	s, squash, race, box := raceRepo(t)
	script := "rm '" + race + "'\ncd '" + box + "' && unset WARDEN_HOOK && '" + wardenBin + "' run pre-push --attest-only\n"
	if err := os.WriteFile(race, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code := s.run("reattest", "--commit", squash, "--runner", "mac", "--push")
	theirs := s.remoteNote(squash)
	if code != 0 || strings.Contains(out, "and pushed") || !strings.Contains(out, "the remote") {
		t.Errorf("reattest: %d, want 0 and the remote's note named as the one that stands\n%s", code, out)
	}
	if got := s.gitOut("notes", "--ref=warden", "list", squash); got != theirs {
		t.Errorf("this clone keeps %s, the remote has %s", got, theirs)
	}
}

// A note whose signer is not on the roster proves nothing, so ours stays, and
// the conflict is reported as before.
func TestGoldenFleet_AReattestationDoesNotYieldToAStranger(t *testing.T) {
	t.Parallel()
	s, squash, _, box := raceRepo(t)
	if out, code := s.run("reattest", "--commit", squash, "--runner", "mac"); code != 0 {
		t.Fatalf("reattest: %d\n%s", code, out)
	}
	mine := s.gitOut("notes", "--ref=warden", "list", squash)
	s.gateIn(box, t.TempDir())
	theirs := s.remoteNote(squash)

	out, code := s.run("reattest", "--commit", squash, "--runner", "mac", "--push")
	if code == 0 || !strings.Contains(out, "by hand") {
		t.Errorf("reattest: %d, want a reported conflict\n%s", code, out)
	}
	if got := s.gitOut("notes", "--ref=warden", "list", squash); got != mine || s.remoteNote(squash) != theirs {
		t.Errorf("this clone has %s, want its own %s", got, mine)
	}
}
