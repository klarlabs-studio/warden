package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// reuseRepo is pushRepo whose steps log every run to a file, so a test can
// assert which push ran them, with the remote's pre-receive hook armed to
// refuse the next push once.
type reuseRepo struct {
	h      *harness
	remote string
	log    string
}

func newReuseRepo(t *testing.T) *reuseRepo {
	t.Helper()
	h, remote := pushRepo(t)
	log := filepath.Join(t.TempDir(), "ran.log")
	h.write(".warden.yaml", "hooks: { pre_commit: true, pre_push: true }\n"+
		"commands: { lint: \"echo lint >> '"+log+"'\", test: \"echo test >> '"+log+"'\" }\n"+
		"steps: { pre_commit: [lint], pre_push: [test, lint] }\n")
	h.git("add", ".warden.yaml")
	h.git("commit", "--no-verify", "-m", "log the steps")
	h.git("push", "--no-verify", "origin", "main")
	return &reuseRepo{h: h, remote: remote, log: log}
}

// refuseNextPush makes the remote refuse the next push once, after the
// pre-push hook ran: the transport failing after a passed gate, as a
// dropped SSH connection does (#526).
func (r *reuseRepo) refuseNextPush() {
	r.h.t.Helper()
	marker := filepath.Join(r.remote, "refuse-once")
	// Only a push that updates a branch is refused: warden's own notes and
	// anchor pushes during the gate go through, as when only git's
	// connection drops.
	script := "#!/bin/sh\nbranch=no\nwhile read old new ref; do case \"$ref\" in refs/heads/*) branch=yes;; esac; done\n" +
		"if [ $branch = yes ] && [ -e \"" + marker + "\" ]; then rm -f \"" + marker + "\"; echo 'connection lost' >&2; exit 1; fi\nexit 0\n"
	if err := os.WriteFile(filepath.Join(r.remote, "hooks", "pre-receive"), []byte(script), 0o755); err != nil {
		r.h.t.Fatal(err)
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		r.h.t.Fatal(err)
	}
}

// ran returns and clears the steps logged since the last call.
func (r *reuseRepo) ran() []string {
	r.h.t.Helper()
	data, err := os.ReadFile(r.log)
	if err != nil && !os.IsNotExist(err) {
		r.h.t.Fatal(err)
	}
	_ = os.Remove(r.log)
	return strings.Fields(string(data))
}

func (r *reuseRepo) noteBlob(rev string) string {
	r.h.t.Helper()
	return strings.TrimSpace(gitOut(r.h.t, r.h.dir, "notes", "--ref=warden", "list", rev))
}

// #526: the gate passes, the push itself fails, and `git push` again goes
// through without running a step: the passed gate is reused. Asserted on
// the artifacts: the steps' log on each push, the branch on the remote, and
// the note, which is the first gate's, unchanged.
func TestGoldenFleet_ASecondPushReusesAPassedGate(t *testing.T) {
	t.Parallel()
	r := newReuseRepo(t)
	r.h.write("b.txt", "change\n")
	r.h.git("add", "b.txt")
	r.h.git("commit", "--no-verify", "-m", "change")
	head := strings.TrimSpace(gitOut(t, r.h.dir, "rev-parse", "HEAD"))
	r.refuseNextPush()

	out, code := r.h.gitTry("push", "origin", "main")
	if code == 0 {
		t.Fatalf("the first push must fail at the remote:\n%s", out)
	}
	if ran := r.ran(); len(ran) == 0 {
		t.Fatalf("the first push must run the steps:\n%s", out)
	}
	if !strings.Contains(out, "gate passed") || !strings.Contains(out, "git push") {
		t.Errorf("after a pass, warden must say the gate passed and to run git push again if the push fails:\n%s", out)
	}
	note := r.noteBlob(head)
	if note == "" {
		t.Fatalf("the first gate must have written a note:\n%s", out)
	}

	out, code = r.h.gitTry("push", "origin", "main")
	if code != 0 {
		t.Fatalf("the second push must go through, exit %d:\n%s", code, out)
	}
	if ran := r.ran(); len(ran) != 0 {
		t.Fatalf("the second push ran %v; the passed gate must be reused\n%s", ran, out)
	}
	if !strings.Contains(out, "reused") {
		t.Errorf("the second push must say it reused the passed gate:\n%s", out)
	}
	if got := strings.TrimSpace(gitOut(t, r.remote, "rev-parse", "refs/heads/main")); got != head {
		t.Fatalf("main on the remote is %s, want %s", got, head)
	}
	if got := r.noteBlob(head); got != note {
		t.Fatalf("reuse rewrote the note: %s, was %s", got, note)
	}
}

// Reuse is for the same push only: the same commit pushed to another
// branch (another policy can apply, and another push base) runs the gate.
func TestGoldenFleet_AnotherBranchRunsTheGateAgain(t *testing.T) {
	t.Parallel()
	r := newReuseRepo(t)
	r.h.write("b.txt", "change\n")
	r.h.git("add", "b.txt")
	r.h.git("commit", "--no-verify", "-m", "change")
	r.refuseNextPush()
	if out, code := r.h.gitTry("push", "origin", "main"); code == 0 {
		t.Fatalf("the first push must fail at the remote:\n%s", out)
	}
	r.ran()
	// The same commit on another branch: warden pushes only the checked-out
	// branch, so check it out first.
	r.h.git("checkout", "-q", "-b", "other")
	out, code := r.h.gitTry("push", "-u", "origin", "other")
	if code != 0 {
		t.Fatalf("the push to another branch must pass its own gate, exit %d:\n%s", code, out)
	}
	if ran := r.ran(); len(ran) == 0 {
		t.Fatalf("a push to another branch must run the gate again:\n%s", out)
	}
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}
