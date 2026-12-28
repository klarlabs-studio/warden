package e2e

import (
	"strings"
	"testing"
)

// A secret that one new commit adds and a later one removes stops the push.
// Nothing reaches the remote, the output names the commit, the file and the
// line and never the secret, and the way out it gives works.
func TestE2E_CredentialsStopsAPushWithASecretInItsCommits(t *testing.T) {
	t.Parallel()
	h, remote := pushRepo(t)
	h.write(".warden.yaml", "commands: { test: \"true\" }\nsteps: { pre_push: [rebase, credentials, test] }\ncache: { credentials: [\"**\"] }\n")
	h.git("add", ".warden.yaml")
	h.git("commit", "--no-verify", "-m", "gate")
	h.git("push", "--no-verify", "origin", "main")
	h.git("switch", "-c", "feat")
	push := func() (string, int) { return h.gitTry("push", "-u", "origin", "feat") }
	refs := func() string { return gitOut(t, remote, "for-each-ref", "--format=%(refname) %(objectname)") }

	// Put together here, so that no file of warden's holds such a text.
	token := "ghp" + "_" + strings.Repeat("Zq7x", 9)
	h.write("config.env", "A=1\nTOKEN="+token+"\n")
	h.git("add", "config.env")
	h.git("commit", "--no-verify", "-m", "add")
	bad := h.git("rev-parse", "--short=12", "HEAD")
	h.write("config.env", "A=1\n")
	h.git("commit", "--no-verify", "-am", "remove")

	base := h.git("rev-parse", "origin/main")
	before := refs()
	// Twice: a pass or a cache entry of the final state must not help.
	for range 2 {
		out, code := push()
		if code == 0 {
			t.Fatalf("the push went through:\n%s", out)
		}
		for _, want := range []string{"config.env:2", bad, "git reset --soft " + base[:12], "origin/main", "git stash", "revoke"} {
			if !strings.Contains(out, want) {
				t.Errorf("no %q in:\n%s", want, out)
			}
		}
		if strings.Contains(out, token[4:8]) {
			t.Errorf("the output holds the secret:\n%s", out)
		}
	}
	if after := refs(); after != before {
		t.Errorf("the remote changed:\n%s\n%s", before, after)
	}

	h.git("reset", "--soft", base[:12])
	h.git("commit", "--no-verify", "-m", "one commit")
	if out, code := push(); code != 0 {
		t.Fatalf("the way out does not work: %d\n%s", code, out)
	}
	if got := gitOut(t, remote, "log", "--format=%s", "main..feat"); strings.TrimSpace(got) != "one commit" {
		t.Errorf("the remote has %q", got)
	}
}

// origin can be the private place and the push go to a public one.
func TestE2E_CredentialsJudgesThePushByItsTarget(t *testing.T) {
	t.Parallel()
	h, _ := pushRepo(t)
	h.write(".warden.yaml", "commands: { test: \"true\" }\nsteps: { pre_push: [credentials, test] }\n")
	h.write("config.env", "TOKEN=ghp"+"_"+strings.Repeat("Zq7x", 9)+"\n")
	h.git("add", ".warden.yaml", "config.env")
	h.git("commit", "--no-verify", "-m", "add")
	h.write("config.env", "A=1\n")
	h.git("commit", "--no-verify", "-am", "remove")
	h.git("switch", "-c", "feat")
	h.git("push", "--no-verify", "origin", "feat")
	h.write("more.txt", "more\n")
	h.git("add", "more.txt")
	h.git("commit", "--no-verify", "-m", "more")

	public := t.TempDir()
	gitOut(t, public, "init", "-q", "--bare")
	h.git("remote", "add", "public", public)
	for _, target := range []string{"public", public} {
		if out, code := h.gitTry("push", target, "feat"); code == 0 || !strings.Contains(out, "config.env:1") {
			t.Errorf("push to %s: %d\n%s", target, code, out)
		}
	}
	if refs := gitOut(t, public, "for-each-ref"); strings.TrimSpace(refs) != "" {
		t.Errorf("the public remote has %s", refs)
	}
	if out, code := h.gitTry("push", "origin", "feat"); code != 0 {
		t.Errorf("origin has the old commits already: %d\n%s", code, out)
	}
}
