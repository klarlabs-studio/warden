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
	script := "#!/bin/sh\nfor last; do :; done\ncd \"" + root + "\" && eval \"exec $last\"\n"
	if err := os.WriteFile(ssh, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", s.remote, "symbolic-ref", "HEAD", "refs/heads/main").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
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
	s := newStatusRepo(t)
	if out, code := s.wardenEnv(s.env(s.withGH...), "status", "publish", "--key", "x"); code != 2 {
		t.Fatalf("no --commit: exit %d, want 2\n%s", code, out)
	}
	if got := s.statuses(); len(got) != 0 {
		t.Fatalf("a bad invocation posted %v", got)
	}
}
