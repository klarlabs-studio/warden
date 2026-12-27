//go:build unix

package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// waitFor waits until file exists.
func waitFor(t *testing.T, what, file string) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(file); err == nil {
			return
		}
	}
	t.Fatalf("%s never happened", what)
}

// A push that was withdrawn publishes nothing: git is killed, and the gate it
// started must end with it, wherever it is.
func TestE2E_GateEndsWithItsGit(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		wait, step bool   // where the gate is when git goes
		args       string // of git push
		lastMoment bool   // the step itself outlives git only just
	}{
		"while it waits for the queue": {wait: true, args: "origin topic"},
		"during a step":                {step: true, args: "origin topic"},
		"during a step, forced":        {step: true, args: "--force-with-lease origin topic"},
		"right before it publishes":    {step: true, args: "origin topic", lastMoment: true},
		"right before a forced push":   {step: true, args: "--force-with-lease origin topic", lastMoment: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newByHand(t, "")
			dir := t.TempDir()
			at, gone, passed, pid := filepath.Join(dir, "at"), filepath.Join(dir, "gone"), filepath.Join(dir, "passed"), filepath.Join(dir, "pid")
			step := "true"
			if tc.step {
				// With gone set the step ends at once and passes, so that
				// only a look right before the publication can still stop it.
				step = "touch '" + at + "'; for i in $(seq 1 300); do [ -e '" + gone + "' ] && break; sleep 0.05; done"
				if !tc.lastMoment {
					step = "touch '" + at + "'; sleep 15"
				}
			}
			b.write(".warden.yaml", "commands: { unit: \""+step+"; touch '"+passed+"'\" }\nsteps: { pre_push: [unit] }\n")
			b.git("commit", "--no-verify", "-am", "a step that waits")
			b.git("push", "--no-verify", "origin", "main")
			b.git("switch", "-q", "-c", "topic")
			b.commitFile("one.txt", "1\n")
			b.git("push", "--no-verify", "origin", "topic")
			if strings.Contains(tc.args, "force") {
				b.git("commit", "--no-verify", "--amend", "-m", "rewritten")
			} else {
				b.commitFile("two.txt", "2\n")
			}
			if tc.wait {
				queue := filepath.Join(dir, "queue")
				if err := os.WriteFile(queue, []byte("#!/bin/sh\ntouch '"+at+"'\nsleep 15\nexec \"$@\"\n"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(b.user, "config.yaml"), []byte("pre_push_prefix: ['"+queue+"']\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// The hook leaves its process id, which warden takes over.
			own := readFile(t, shimPath(b.harness, "pre-push"))
			b.hook("echo $$ > '" + pid + "'\n" + strings.TrimPrefix(own, "#!/bin/sh\n"))

			b.unchanged(name, func() {
				out, err := os.Create(filepath.Join(dir, "out"))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = out.Close() }()
				cmd := exec.Command("git", append([]string{"push"}, strings.Fields(tc.args)...)...)
				cmd.Dir, cmd.Stdout, cmd.Stderr = b.dir, out, out
				cmd.Env = append(hookEnv(), "WARDEN_CONFIG_DIR="+b.user, "WARDEN_HOOK=")
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				waitFor(t, "the gate", at)
				if err := cmd.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				_ = cmd.Wait()
				if err := os.WriteFile(gone, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				gate, err := strconv.Atoi(strings.TrimSpace(readFile(t, pid)))
				if err != nil {
					t.Fatal(err)
				}
				limit := time.Now().Add(8 * time.Second)
				for syscall.Kill(gate, 0) == nil {
					if time.Now().After(limit) {
						_ = syscall.Kill(gate, syscall.SIGTERM)
						t.Errorf("the gate went on without git")
						break
					}
					time.Sleep(50 * time.Millisecond)
				}
				if got := readFile(t, out.Name()); !strings.Contains(got, "git push that started this gate is gone") {
					t.Errorf("nothing says why the gate ended:\n%s", got)
				}
			})
			if _, err := os.Stat(passed); err == nil && !tc.lastMoment {
				t.Error("the step went on to its end")
			}
			if b.local("refs/notes/warden") != "" || strings.Contains(gitOut(t, b.dir, "for-each-ref", "--format=%(refname)", "refs/warden"), "attested") {
				t.Error("something waits in a ref that the next publication sends")
			}
		})
	}
}
