package e2e

import (
	"strings"
	"testing"
)

// #445, as found: a repository with a committed .warden.yaml arming both
// hooks. `warden init --hooks=pre-push` in a clone installs the pre-push
// shim and must leave the tracked policy untouched; it used to rewrite it to
// pre_commit: false, which the next commit would have shipped. Neither do
// the hook toggles write it.
func TestE2E_InitOnAConfiguredRepoKeepsTheCommittedPolicy(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.write(".warden.yaml", "# team policy: both hooks\nhooks: { pre_commit: true, pre_push: true }\nsteps:\n  pre_commit: [credentials]\n  pre_push: [credentials]\nrules: []\n")
	h.git("add", ".warden.yaml")
	h.git("commit", "--no-verify", "-m", "policy")

	out, code := h.warden("init", "--pin", e2ePin, "--hooks=pre-push")
	if code != 0 {
		t.Fatalf("init: exit %d\n%s", code, out)
	}
	if !strings.Contains(out, ".warden.yaml exists and is unchanged") {
		t.Errorf("init must say it kept the policy:\n%s", out)
	}
	clean := func(after string) {
		t.Helper()
		if st := strings.TrimSpace(h.git("status", "--porcelain", "--", ".warden.yaml")); st != "" {
			t.Fatalf("%s changed the committed .warden.yaml: %s\n%s", after, st, h.git("diff", "--", ".warden.yaml"))
		}
	}
	clean("init --hooks=pre-push")

	for _, args := range [][]string{
		{"hooks", "enable", "pre-commit", "--pin", e2ePin},
		{"hooks", "disable", "pre-push"},
	} {
		if out, code := h.warden(args...); code != 0 {
			t.Fatalf("%v: exit %d\n%s", args, code, out)
		}
		clean(strings.Join(args, " "))
	}
}
