package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// byHand is a repository with a remote and armed hooks, one user and one log
// of the steps that ran.
type byHand struct {
	*harness
	remote, user, ran string
}

func newByHand(t *testing.T, config string) byHand {
	t.Helper()
	h, remote := pushRepo(t)
	b := byHand{harness: h, remote: remote, user: t.TempDir(), ran: filepath.Join(t.TempDir(), "ran")}
	h.write(".warden.yaml", "commands: { unit: \"echo x >> '"+b.ran+"'\" }\nsteps: { pre_commit: [unit], pre_push: [unit] }\n"+config)
	h.git("add", ".warden.yaml")
	h.git("commit", "--no-verify", "-m", "gate")
	return b
}

func (b byHand) run(env []string, name string, args ...string) (string, int) {
	b.t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = b.dir
	// The suite itself may run in a push's gate, whose GIT_PREFIX is not ours.
	cmd.Env = slices.DeleteFunc(append(append(hookEnv(), "WARDEN_CONFIG_DIR="+b.user), env...), func(kv string) bool {
		return strings.HasPrefix(kv, "GIT_PREFIX=") || strings.HasPrefix(kv, "WARDEN_HOOK=")
	})
	out, err := cmd.CombinedOutput()
	if err != nil && cmd.ProcessState == nil {
		b.t.Fatal(err)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

func (b byHand) gate(args ...string) (string, int) {
	b.t.Helper()
	return b.run(nil, wardenBin, append([]string{"run", "pre-push"}, args...)...)
}

// refs is every ref of the remote with its value.
func (b byHand) refs() string {
	return gitOut(b.t, b.remote, "for-each-ref", "--format=%(refname) %(objectname)")
}

func (b byHand) steps() int {
	data, _ := os.ReadFile(b.ran)
	return strings.Count(string(data), "x")
}

func (b byHand) local(ref string) string {
	out, _ := exec.Command("git", "-C", b.dir, "rev-parse", "-q", "--verify", ref).Output()
	return strings.TrimSpace(string(out))
}

// unchanged runs f and compares everything the remote holds.
func (b byHand) unchanged(what string, f func()) {
	b.t.Helper()
	before := b.refs()
	f()
	if after := b.refs(); after != before {
		b.t.Errorf("%s changed the remote:\nbefore\n%s\nafter\n%s", what, before, after)
	}
}

// A gate git did not start checks, publishes nothing and says so. The next
// push reuses it and publishes then.
func TestE2E_GateByHandPublishesNothing(t *testing.T) {
	t.Parallel()
	b := newByHand(t, "")
	head := b.commitFile("work.txt", "not ready\n")
	b.unchanged("a gate by hand", func() {
		out, code := b.gate()
		if code != 4 || !strings.Contains(out, "nothing was published or pushed") {
			t.Errorf("without a terminal: exit %d, want 4\n%s", code, out)
		}
		for _, untrue := range []string{"git is completing the push", "git pushes it now", "commit was pushed", "Repair publication"} {
			if strings.Contains(out, untrue) {
				t.Errorf("the output says %q:\n%s", untrue, out)
			}
		}
		for _, way := range []string{"--publish", "--attest-only", "--local"} {
			if !strings.Contains(out, way) {
				t.Errorf("the output does not name %s:\n%s", way, out)
			}
		}
		if out, code := b.gate("--local"); code != 0 {
			t.Errorf("--local: exit %d, want 0\n%s", code, out)
		}
	})
	if b.local("refs/notes/warden") != "" || b.local("refs/warden/attested/"+head) != "" {
		t.Error("the note or the commit sits in a ref that a later publication sends")
	}
	note := gitOut(t, b.dir, "notes", "--ref=warden-local", "list", head)

	ran := b.steps()
	if out, code := b.run(nil, "git", "push", "origin", "main"); code != 0 || !strings.Contains(out, "reused") {
		t.Fatalf("push: %d\n%s", code, out)
	}
	if b.steps() != ran {
		t.Error("the push ran the steps again")
	}
	if got := gitOut(t, b.remote, "notes", "--ref=warden", "list", head); got != note {
		t.Errorf("published note %s, want the very note of the gate by hand, %s", got, note)
	}
	if remoteRef(t, b.remote, "refs/heads/main") != head || remoteRef(t, b.remote, "refs/warden/attested/"+head) != head {
		t.Error("the push did not publish the commit and its anchor")
	}
	if strings.Contains(b.refs(), "local") {
		t.Errorf("a local ref was pushed:\n%s", b.refs())
	}
}

// A rewritten branch, and every way warden pushes by itself: a gate by hand
// touches no remote branch and moves no local one.
func TestE2E_GateByHandNeverTouchesABranch(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		config string
		args   []string
	}{
		"push.force lease":        {},
		"push.force never":        {config: "push: { force: never }\n"},
		"a pull request to open":  {config: "pr: { enabled: true, base: main }\n"},
		"a status to post":        {config: "status: { enabled: true }\n"},
		"publish":                 {args: []string{"--publish"}},
		"publish, a pull request": {config: "pr: { enabled: true, base: main }\n", args: []string{"--publish"}},
	} {
		t.Run(name, func(t *testing.T) {
			b := newByHand(t, tc.config)
			b.commitFile("one.txt", "1\n")
			b.git("push", "--no-verify", "origin", "main")
			b.git("commit", "--no-verify", "--amend", "-m", "rewritten")
			b.commitFile("two.txt", "2\n")
			head, branch := b.local("HEAD"), remoteRef(t, b.remote, "refs/heads/main")
			bin := t.TempDir()
			called := filepath.Join(bin, "called")
			if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\necho \"$@\" >> '"+called+"'\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			out, code := b.run([]string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")}, wardenBin, append([]string{"run", "pre-push"}, tc.args...)...)
			if want := map[bool]int{true: 0, false: 4}[len(tc.args) > 0]; code != want {
				t.Errorf("exit %d, want %d\n%s", code, want, out)
			}
			for _, untrue := range []string{"already pushed", "commit was pushed", "failed to push some refs"} {
				if strings.Contains(out, untrue) {
					t.Errorf("the output says %q:\n%s", untrue, out)
				}
			}
			if got := remoteRef(t, b.remote, "refs/heads/main"); got != branch {
				t.Errorf("the remote branch moved from %s to %s:\n%s", branch, got, out)
			}
			if b.local("HEAD") != head {
				t.Error("the local branch moved")
			}
			published := remoteRef(t, b.remote, "refs/warden/attested/"+head) != ""
			if published != (len(tc.args) > 0) {
				t.Errorf("published = %v\n%s", published, b.refs())
			}
			if data, _ := os.ReadFile(called); strings.Contains(string(data), "pr create") || strings.Contains(string(data), "statuses/") {
				t.Errorf("the forge was asked to change something:\n%s", data)
			}
		})
	}
}

// A step that rewrites the commit: the branch stays, and no note claims that
// the commit on it was checked.
func TestE2E_GateByHandWithARewritingStep(t *testing.T) {
	t.Parallel()
	b := newByHand(t, "")
	b.write(".warden.yaml", "commands: { unit: \"git commit --amend --no-verify -qm rewritten\" }\nsteps: { pre_push: [unit] }\n")
	b.git("add", ".warden.yaml")
	b.git("commit", "--no-verify", "-m", "a step that rewrites")
	head := b.local("HEAD")
	b.unchanged("a rewriting gate by hand", func() {
		for flag, want := range map[string]int{"": 4, "--local": 0, "--publish": 4} {
			out, code := b.gate(strings.Fields(flag)...)
			if code != want || !strings.Contains(out, "no note was written") || strings.Contains(out, "its note stays") {
				t.Errorf("%q: exit %d, want %d\n%s", flag, code, want, out)
			}
		}
	})
	if b.local("HEAD") != head || b.local("refs/notes/warden-local") != "" {
		t.Error("the branch moved, or a note claims a commit that was not checked")
	}
}

// What another publication sends later: neither the local note nor the commit.
func TestE2E_GateByHandStaysLocalWhenOthersPublish(t *testing.T) {
	t.Parallel()
	b := newByHand(t, "")
	b.git("switch", "-q", "-c", "private")
	secret := b.commitFile("private.txt", "stays here\n")
	if out, code := b.gate("--local"); code != 0 {
		t.Fatalf("gate: %d\n%s", code, out)
	}
	// As a warden before this change left it.
	b.git("update-ref", "refs/warden/attested/"+secret, secret)
	b.git("switch", "-q", "main")
	b.commitFile("public.txt", "p\n")
	if out, code := b.run(nil, "git", "push", "origin", "main"); code != 0 {
		t.Fatalf("push: %d\n%s", code, out)
	}
	if out, err := exec.Command("git", "-C", b.remote, "cat-file", "-e", secret).CombinedOutput(); err == nil {
		t.Errorf("the private commit is on the remote:\n%s%s", b.refs(), out)
	}
}

// git asks the hook also when there is nothing to push. Nothing is published
// then either, and such a push succeeds as before.
func TestE2E_PushOfNothingStillSucceeds(t *testing.T) {
	t.Parallel()
	b := newByHand(t, "")
	if out, code := b.run(nil, "git", "push", "origin", "main"); code != 0 {
		t.Fatalf("push: %d\n%s", code, out)
	}
	b.unchanged("a push of nothing", func() {
		if out, code := b.run(nil, "git", "push", "origin", "main"); code != 0 {
			t.Errorf("a push of nothing: exit %d\n%s", code, out)
		}
	})
}

// --attest-only publishes the note: that is what it is for. Kiln relies on it.
func TestE2E_AttestOnlyStillPublishes(t *testing.T) {
	t.Parallel()
	b := newByHand(t, "")
	head := b.commitFile("one.txt", "1\n")
	if out, code := b.gate("--attest-only"); code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if gitOut(t, b.remote, "notes", "--ref=warden", "list", head) == "" || remoteRef(t, b.remote, "refs/warden/attested/"+head) != head {
		t.Errorf("not published:\n%s", b.refs())
	}
	if remoteRef(t, b.remote, "refs/heads/main") == head {
		t.Error("--attest-only pushed the branch")
	}
}
