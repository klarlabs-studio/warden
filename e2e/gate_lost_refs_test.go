package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// hook puts body in place of warden's own pre-push hook.
func (b byHand) hook(body string) {
	b.t.Helper()
	if err := os.WriteFile(filepath.Join(b.dir, ".git", "hooks", "pre-push"), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		b.t.Fatal(err)
	}
}

// push runs git push, on a pseudo-terminal when tty is set, where the exit
// status is read from the transcript: script(1) does not hand it on everywhere.
func (b byHand) push(tty bool, args ...string) (string, bool) {
	b.t.Helper()
	if !tty {
		out, code := b.run(nil, "git", append([]string{"push"}, args...)...)
		return out, code == 0
	}
	if _, err := exec.LookPath("script"); err != nil {
		b.t.Fatal("script(1) is needed to provide a terminal")
	}
	inner := "git push " + strings.Join(args, " ") + " && echo push-went-out"
	call := []string{"-qec", inner, "/dev/null"}
	if runtime.GOOS == "darwin" || strings.HasSuffix(runtime.GOOS, "bsd") {
		call = []string{"-q", "/dev/null", "sh", "-c", inner}
	}
	out, _ := b.run([]string{"TERM=xterm"}, "script", call...)
	return out, strings.Contains(out, "push-went-out")
}

// lostRefs are hooks that start warden without git's ref list.
var lostRefs = map[string]struct {
	hook string
	tty  bool
}{
	"the wrapper read it":         {hook: "cat > /dev/null\nwarden run pre-push"},
	"the wrapper has no stdin":    {hook: "warden run pre-push < /dev/null"},
	"the wrapper has a terminal":  {hook: "warden run pre-push < /dev/tty", tty: true},
	"no stdin, but on a terminal": {hook: "warden run pre-push < /dev/null", tty: true},
}

// git pushes the branch when its hook exits 0. A gate that never learned what
// git pushes keeps its note in the clone, so it must not let that push go on.
func TestE2E_PushWhoseRefListIsLostIsStopped(t *testing.T) {
	t.Parallel()
	for name, tc := range lostRefs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newByHand(t, "")
			own, err := os.ReadFile(filepath.Join(b.dir, ".git", "hooks", "pre-push"))
			if err != nil {
				t.Fatal(err)
			}
			head := b.commitFile("work.txt", "w\n")
			b.hook(tc.hook)
			b.unchanged("a push whose ref list is lost", func() {
				out, ok := b.push(tc.tty, "origin", "main")
				if ok {
					t.Errorf("the push went on without a published note:\n%s", out)
				}
				for _, want := range []string{"named no branch", "use_stdin: true", "nothing to push", "exit 4"} {
					if !strings.Contains(out, want) {
						t.Errorf("no word of %q:\n%s", want, out)
					}
				}
				if strings.Contains(out, "started by hand") {
					t.Errorf("git started this gate:\n%s", out)
				}
			})

			// With the list passed on, the next push reuses the pass.
			ran := b.steps()
			b.hook(strings.TrimPrefix(string(own), "#!/bin/sh\n"))
			if out, ok := b.push(false, "origin", "main"); !ok || b.steps() != ran {
				t.Fatalf("the repaired push: ok = %v, steps %d, want %d\n%s", ok, b.steps(), ran, out)
			}
			if gitOut(t, b.remote, "notes", "--ref=warden", "list", head) == "" || remoteRef(t, b.remote, "refs/heads/main") != head {
				t.Errorf("not published:\n%s", b.refs())
			}
		})
	}
}

// git leaves a branch it would reject out of the list. Nobody asked for the
// remote branch to be replaced, so warden does not do it, and names the way.
func TestE2E_UnforcedPushOfARewrittenBranchIsStopped(t *testing.T) {
	t.Parallel()
	b := newByHand(t, "")
	b.commitFile("one.txt", "1\n")
	b.git("push", "--no-verify", "origin", "main")
	b.git("commit", "--no-verify", "--amend", "-m", "rewritten")
	b.unchanged("an unforced push", func() {
		out, ok := b.push(false, "origin", "main")
		if ok || !strings.Contains(out, "does not fast-forward") || !strings.Contains(out, "git push --force-with-lease") {
			t.Errorf("ok = %v\n%s", ok, out)
		}
	})
	if out, _ := b.push(false, "--force-with-lease", "origin", "main"); remoteRef(t, b.remote, "refs/heads/main") != b.local("HEAD") {
		t.Errorf("the forced push did not land:\n%s", out)
	}
}

// A commit the remote's branch already holds: the push may go on, and warden
// still says what it did not learn.
func TestE2E_LostRefListOfAPushedCommit(t *testing.T) {
	t.Parallel()
	for name, tc := range lostRefs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newByHand(t, "")
			b.commitFile("two.txt", "2\n")
			b.git("push", "--no-verify", "origin", "main")
			b.hook(tc.hook)
			for _, at := range []string{"HEAD", "HEAD~1"} {
				b.git("switch", "-q", "--detach", at)
				b.unchanged(at, func() {
					out, ok := b.push(tc.tty, "origin", "main")
					if !ok || !strings.Contains(out, "named no branch") || !strings.Contains(out, "already on origin") {
						t.Errorf("%s: ok = %v\n%s", at, ok, out)
					}
				})
			}
		})
	}
}

// The remote decides, not what this clone remembers of it.
func TestE2E_LostRefListAsksTheRemote(t *testing.T) {
	t.Parallel()
	b := newByHand(t, "")
	b.commitFile("two.txt", "2\n")
	b.git("push", "--no-verify", "origin", "main")
	gitOut(t, b.remote, "update-ref", "refs/heads/main", b.local("HEAD~1"))
	b.hook("cat > /dev/null\nwarden run pre-push")
	b.unchanged("a push of a commit the remote dropped", func() {
		if out, ok := b.push(false, "origin", "main"); ok {
			t.Errorf("the push went on:\n%s", out)
		}
	})
}

// A hook that says --local asked for the check alone: the push goes on, and
// warden says that no note went out.
func TestE2E_LostRefListWithLocal(t *testing.T) {
	t.Parallel()
	b := newByHand(t, "")
	head := b.commitFile("two.txt", "2\n")
	b.hook("cat > /dev/null\nwarden run pre-push --local")
	out, ok := b.push(false, "origin", "main")
	if !ok || !strings.Contains(out, "no note was published") {
		t.Errorf("ok = %v\n%s", ok, out)
	}
	if remoteRef(t, b.remote, "refs/warden/attested/"+head) != "" || remoteRef(t, b.remote, "refs/notes/warden") != "" {
		t.Errorf("--local published:\n%s", b.refs())
	}
}

// Lefthook passes the ref list on only when its configuration says so.
func TestE2E_LefthookThatRunsWardenNeedsUseStdin(t *testing.T) {
	t.Parallel()
	hookTool(t, "lefthook")
	b := newByHand(t, "")
	config := "pre-push:\n  jobs:\n    - name: warden\n      run: warden run pre-push\n"
	b.write("lefthook.yml", config)
	b.git("add", "lefthook.yml")
	b.git("commit", "--no-verify", "-m", "lefthook")
	if out, code := b.run(nil, "lefthook", "install", "--force"); code != 0 {
		t.Fatalf("lefthook install: %s", out)
	}
	for _, tty := range []bool{false, true} {
		b.unchanged("Lefthook without use_stdin", func() {
			if out, ok := b.push(tty, "origin", "main"); ok || !strings.Contains(out, "use_stdin: true") {
				t.Errorf("terminal = %v: the push went on, or nothing says why it stopped:\n%s", tty, out)
			}
		})
	}
	b.write("lefthook.yml", config+"      use_stdin: true\n")
	b.git("commit", "--no-verify", "-am", "pass the refs on")
	if out, ok := b.push(true, "origin", "main"); !ok {
		t.Fatalf("with use_stdin:\n%s", out)
	}
	if head := b.local("HEAD"); remoteRef(t, b.remote, "refs/heads/main") != head || gitOut(t, b.remote, "notes", "--ref=warden", "list", head) == "" {
		t.Errorf("not published:\n%s", b.refs())
	}
}
