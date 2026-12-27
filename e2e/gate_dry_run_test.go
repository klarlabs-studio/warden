package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// noForge puts a gh in front that records its calls, and returns the
// environment with it and the file it writes.
func (b byHand) noForge() (env []string, called string) {
	b.t.Helper()
	bin := b.t.TempDir()
	called = filepath.Join(bin, "called")
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\necho \"$@\" >> '"+called+"'\n"), 0o755); err != nil {
		b.t.Fatal(err)
	}
	return []string{"PATH=" + bin + string(os.PathListSeparator) + filepath.Dir(wardenBin) + string(os.PathListSeparator) + os.Getenv("PATH")}, called
}

// git starts the hook for a dry run like for any push and does not say so.
// Whatever way it is written: the gate runs, and nothing leaves this clone.
func TestE2E_DryRunPublishesNothing(t *testing.T) {
	t.Parallel()
	const everything = "pr: { enabled: true, base: main }\nstatus: { enabled: true }\n"
	for name, tc := range map[string]struct {
		push   string // the arguments of git
		hook   string // in place of warden's own
		config string
		tty    bool
	}{
		"--dry-run":                 {push: "push --dry-run origin topic"},
		"-n":                        {push: "push -n origin topic"},
		"after the refs":            {push: "push origin topic --dry-run"},
		"with a lease":              {push: "push --dry-run --force-with-lease origin topic"},
		"-fn":                       {push: "push -fn origin topic"},
		"shortened, porcelain":      {push: "push --dr --porcelain origin topic"},
		"options of git itself":     {push: "--no-pager -c push.default=current push -n origin"},
		"an alias":                  {push: "-c alias.try=push\\ --dry-run try origin topic"},
		"a shell alias":             {push: "-c alias.try=!git\\ push\\ --dry-run\\ origin\\ topic try"},
		"a pull request, a status":  {push: "push -n origin topic", config: everything},
		"never force":               {push: "push -n origin topic", config: "push: { force: never }\n"},
		"processes between":         {push: "push -n origin topic", hook: "sh -c 'sh -c \"warden run pre-push; exit \\$?\"; exit $?'"},
		"a hook with --attest-only": {push: "push -n origin topic", hook: "warden run pre-push --attest-only"},
		"a hook with --publish":     {push: "push -n origin topic", hook: "warden run pre-push --publish"},
		"the refs are lost":         {push: "push -n origin topic", hook: "warden run pre-push < /dev/null"},
		"on a terminal":             {push: "push -n origin topic", hook: "warden run pre-push < /dev/tty", tty: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newByHand(t, tc.config)
			b.git("push", "--no-verify", "origin", "main")
			b.git("switch", "-q", "-c", "topic")
			b.commitFile("one.txt", "1\n")
			b.git("push", "--no-verify", "origin", "topic")
			// git names a rewritten branch to the hook only when it is forced.
			if strings.Contains(tc.push, "force") || strings.Contains(tc.push, "-fn") {
				b.git("commit", "--no-verify", "--amend", "-m", "rewritten")
			} else {
				b.commitFile("two.txt", "2\n")
			}
			head, own := b.local("HEAD"), readFile(t, shimPath(b.harness, "pre-push"))
			if tc.hook != "" {
				b.hook(tc.hook)
			}
			env, called := b.noForge()
			b.unchanged(name, func() {
				var out string
				if tc.tty {
					out, _ = b.push(true, strings.Fields(strings.TrimPrefix(tc.push, "push "))...)
				} else {
					var code int
					if out, code = b.run(env, "sh", "-c", "git "+tc.push); code != 0 {
						t.Errorf("exit %d\n%s", code, out)
					}
				}
				if !strings.Contains(out, "dry run: nothing was published") {
					t.Errorf("no word of the dry run:\n%s", out)
				}
				for _, untrue := range []string{"git pushes it now", "already pushed", "pushed " + head[:12], "started by hand", "exit 4"} {
					if strings.Contains(out, untrue) {
						t.Errorf("the output says %q:\n%s", untrue, out)
					}
				}
			})
			if b.steps() != 1 {
				t.Errorf("the gate ran %d times, want once", b.steps())
			}
			if data, _ := os.ReadFile(called); strings.Contains(string(data), "pr create") || strings.Contains(string(data), "statuses/") {
				t.Errorf("the forge was asked to change something:\n%s", data)
			}
			if b.local("HEAD") != head || b.local("refs/notes/warden") != "" || b.local("refs/warden/attested/"+head) != "" {
				t.Error("the branch moved, or something waits in a ref that is published")
			}

			// The real push publishes.
			if tc.config != "" {
				return
			}
			b.hook(strings.TrimPrefix(own, "#!/bin/sh\n"))
			b.git("push", "--no-verify", "origin", ":topic")
			if out, code := b.run(nil, "git", "push", "origin", "topic"); code != 0 && code != 1 {
				t.Fatalf("the real push: %d\n%s", code, out)
			}
			if remoteRef(t, b.remote, "refs/heads/topic") != head || gitOut(t, b.remote, "notes", "--ref=warden", "list", head) == "" {
				t.Errorf("the real push did not publish:\n%s", b.refs())
			}
		})
	}
}

// The pass of a dry run is kept: the push after it runs no step again.
func TestE2E_DryRunPassIsReused(t *testing.T) {
	t.Parallel()
	b := newByHand(t, "")
	head := b.commitFile("one.txt", "1\n")
	// The second one must not publish what the first one kept.
	b.unchanged("two dry runs", func() {
		for range 2 {
			if out, code := b.run(nil, "git", "push", "--dry-run", "origin", "main"); code != 0 || !strings.Contains(out, "dry run: nothing was published") {
				t.Fatalf("dry run: %d\n%s", code, out)
			}
		}
	})
	ran := b.steps()
	out, code := b.run(nil, "git", "push", "origin", "main")
	if code != 0 || b.steps() != ran || !strings.Contains(out, "reused") {
		t.Errorf("push: %d, steps %d, want %d\n%s", code, b.steps(), ran, out)
	}
	if remoteRef(t, b.remote, "refs/heads/main") != head || gitOut(t, b.remote, "notes", "--ref=warden", "list", head) == "" {
		t.Errorf("not published:\n%s", b.refs())
	}
}

// A failing gate stops the dry run, as it would stop the push, and tells the
// forge nothing.
func TestE2E_DryRunOfAFailingGate(t *testing.T) {
	t.Parallel()
	b := newByHand(t, "status: { enabled: true }\npr: { enabled: true, base: main }\n")
	b.write(".warden.yaml", strings.Replace(readFile(t, filepath.Join(b.dir, ".warden.yaml")), "echo x", "false; exit 1; echo x", 1))
	b.git("commit", "--no-verify", "-am", "a failing gate")
	env, called := b.noForge()
	b.unchanged("a failing dry run", func() {
		if out, code := b.run(env, "git", "push", "--dry-run", "origin", "main"); code == 0 {
			t.Errorf("the dry run passed:\n%s", out)
		}
	})
	if data, _ := os.ReadFile(called); strings.Contains(string(data), "statuses/") || strings.Contains(string(data), "pr create") {
		t.Errorf("the forge was asked to change something:\n%s", data)
	}
}

// What only looks like a dry run is a push, and is published.
func TestE2E_NotADryRun(t *testing.T) {
	t.Parallel()
	for name, push := range map[string]string{
		"a value called -n":   "push -o -n origin main",
		"taken back":          "push --dry-run --no-dry-run origin main",
		"a value in a bundle": "push -vo n origin main",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newByHand(t, "push: { force: never }\n")
			gitOut(t, b.remote, "config", "receive.advertisePushOptions", "true")
			head := b.commitFile("one.txt", "1\n")
			out, code := b.run(nil, "sh", "-c", "git "+push)
			if strings.Contains(out, "dry run") || gitOut(t, b.remote, "notes", "--ref=warden", "list", head) == "" {
				t.Errorf("exit %d, not published:\n%s\n%s", code, out, b.refs())
			}
		})
	}
}

// A hook that warden keeps, such as the one of Git LFS, uploads: not in a dry
// run, neither behind the gate nor when there is nothing to gate.
func TestE2E_DryRunLeavesTheKeptHookOut(t *testing.T) {
	t.Parallel()
	h, _ := pushRepo(t)
	log := filepath.Join(t.TempDir(), "log")
	existingHook(t, h, "pre-push", recorder(log))
	h.commitFile("one.txt", "1\n")
	h.git("update-ref", "refs/tags/v1", "HEAD")
	for _, ref := range []string{"main", "v1"} {
		out, code := h.gitTry("push", "--dry-run", "origin", ref)
		if data, err := os.ReadFile(log); err == nil {
			t.Errorf("%s: the kept hook ran (exit %d):\n%s\n%s", ref, code, data, out)
		}
	}
}
