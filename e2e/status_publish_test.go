package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// forgeView serves a statusRepo's bare remote as git@github.com:acme/widget.git
// through a fake ssh, so warden status publish maps the URL to a forge
// repository and reads the remote through that same URL.
func forgeView(t *testing.T, s *statusRepo) []string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "acme"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(s.remote, filepath.Join(root, "acme", "widget.git")); err != nil {
		t.Fatal(err)
	}
	ssh := filepath.Join(t.TempDir(), "fake-ssh")
	// FAKE_SSH_COUNT counts the calls; from the FAKE_SSH_FAIL_FROM-th on it
	// fails, echoing its arguments as a confused ssh might (the host argument
	// carries the URL's userinfo).
	script := `#!/bin/sh
n=$(cat "$FAKE_SSH_COUNT" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$FAKE_SSH_COUNT"
if [ -n "$FAKE_SSH_FAIL_FROM" ] && [ "$n" -ge "$FAKE_SSH_FAIL_FROM" ]; then echo "ssh: connect to $*: refused" >&2; exit 255; fi
for last; do :; done
cmd=$(printf '%s' "$last" | sed "s#'/#'#")
cd "` + root + `" && eval "exec $cmd"
`
	if err := os.WriteFile(ssh, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	s.git("remote", "set-url", "origin", "git@github.com:acme/widget.git")
	return append(append([]string{}, s.withGH...), "GIT_SSH_COMMAND='"+ssh+"'")
}

func refsOf(t *testing.T, dir string, pattern ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir, "for-each-ref", "--format=%(refname) %(objectname)"}, pattern...)...).Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// ADR 0015 §2: a commit gated with its status post lost posts warden/gate
// from its note on the remote, to the repository origin names, under the
// name main configures; nothing is written to the remote and no private ref
// stays behind. A signer the caller does not pin posts nothing and exits 1.
func TestGoldenFleet_StatusPublishPostsFromTheRemoteNote(t *testing.T) {
	t.Parallel()
	s := newStatusRepo(t)
	rec, out := s.gate(nil)
	if !rec.FullScope() {
		t.Fatalf("the gate must be full:\n%s", out)
	}
	head := s.revParse("HEAD")
	s.statuses() // the gate's own post; what follows is the command's
	env := forgeView(t, s)
	key := s.fingerprint()
	remoteBefore := refsOf(t, s.remote)

	out, code := s.wardenEnv(s.env(env...), "status", "publish", "--commit", head, "--key", strings.Repeat("0", 64))
	if code != 1 || !strings.Contains(out, "NOT posted") || !strings.Contains(out, "not trusted") {
		t.Fatalf("an unpinned signer: exit %d, want 1 and why\n%s", code, out)
	}
	if got := s.statuses(); len(got) != 0 {
		t.Fatalf("a refused publish posted %v", got)
	}

	out, code = s.wardenEnv(s.env(env...), "status", "publish", "--commit", head, "--key", key)
	if code != 0 {
		t.Fatalf("status publish exited %d:\n%s", code, out)
	}
	if got := s.statuses(); len(got) != 1 || got[0] != "success "+head {
		t.Fatalf("posted %v, want one success for %s\n%s", got, head, out)
	}
	asked, err := os.ReadFile(s.ghLog)
	if err != nil {
		t.Fatal(err)
	}
	last := strings.Split(strings.TrimSpace(string(asked)), "\n")
	call := last[len(last)-1]
	for _, want := range []string{"--hostname github.com", "repos/acme/widget/statuses/" + head, "context=warden/gate"} {
		if !strings.Contains(call, want) {
			t.Errorf("gh was called without %q: %s", want, call)
		}
	}
	if strings.Contains(call, "{owner}") {
		t.Errorf("gh was left to pick the repository: %s", call)
	}
	if after := refsOf(t, s.remote); after != remoteBefore {
		t.Fatalf("the remote changed:\n%s\nwas:\n%s", after, remoteBefore)
	}
	if left := refsOf(t, s.dir, "refs/warden/private/"); left != "" {
		t.Fatalf("private refs left behind:\n%s", left)
	}
}

// A bad invocation is exit 2, before anything is read.
func TestGoldenFleet_StatusPublishBadInvocation(t *testing.T) {
	t.Parallel()
	s := newStatusRepo(t)
	if out, code := s.wardenEnv(s.env(s.withGH...), "status", "publish", "--key", "x"); code != 2 {
		t.Fatalf("no --commit: exit %d, want 2\n%s", code, out)
	}
	if got := s.statuses(); len(got) != 0 {
		t.Fatalf("a bad invocation posted %v", got)
	}
}

// #523 review: a remote whose URL carries a token never has it repeated,
// on stdout or stderr, whichever network call fails: the first ls-remote,
// a fetch, or the re-read after posting.
func TestGoldenFleet_StatusPublishNeverPrintsTheRemotesToken(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		failFrom string
	}{
		{"ls-remote", "1"},
		{"the fetch", "2"},
		{"the re-read", "4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStatusRepo(t)
			s.gate(nil)
			head := s.revParse("HEAD")
			env := forgeView(t, s)
			s.git("remote", "set-url", "origin", credURL("ssh", "git:FAKETOKEN", "github.com/acme/widget.git"))
			env = append(env, "FAKE_SSH_COUNT="+filepath.Join(t.TempDir(), "count"), "FAKE_SSH_FAIL_FROM="+tc.failFrom)
			out, code := s.wardenEnv(s.env(env...), "status", "publish", "--commit", head, "--key", s.fingerprint())
			if code != 1 || !strings.Contains(out, "refused") {
				t.Fatalf("exit %d, want 1 naming the refused connection:\n%s", code, out)
			}
			if strings.Contains(out, "FAKETOKEN") {
				t.Fatalf("the token was printed:\n%s", out)
			}
		})
	}
}

// credURL assembles a URL with userinfo at run time: a fixture, written so
// no literal URL with a password sits in the source for a scanner to flag.
func credURL(scheme, userinfo, rest string) string {
	return scheme + "://" + userinfo + "@" + rest
}

// #523 review: a URL given as --remote, user:token or a bare token, never
// appears on stdout or stderr.
func TestGoldenFleet_StatusPublishNeverPrintsATokenGivenAsTheRemote(t *testing.T) {
	t.Parallel()
	s := newStatusRepo(t)
	s.gate(nil)
	head := s.revParse("HEAD")
	for _, remote := range []string{
		credURL("https", "u:FAKETOKEN", "github.invalid/acme/widget.git"),
		credURL("https", "FAKETOKEN", "github.invalid/acme/widget.git"),
	} {
		out, code := s.wardenEnv(s.env(s.withGH...), "status", "publish", "--commit", head, "--key", s.fingerprint(), "--remote", remote)
		if code != 1 || !strings.Contains(out, "NOT posted") {
			t.Fatalf("exit %d, want a refusal:\n%s", code, out)
		}
		if strings.Contains(out, "FAKETOKEN") {
			t.Fatalf("the token was printed:\n%s", out)
		}
	}
}
