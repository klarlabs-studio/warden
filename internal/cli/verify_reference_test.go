package cli

import (
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// Review of 7f3380da, (a): on one commit, --require-reference-steps is a gate
// like --min-profile, so it needs a pinned --key; the roster in the checkout
// under test cannot vouch for that checkout. The plain --against report keeps
// the fallback: it decides nothing. --range reads its roster from BASE.
func TestRefuseReference_RequireNeedsAPinnedKeyOnOneCommit(t *testing.T) {
	for name, tc := range map[string]struct {
		against, rangeSpec, keys string
		require, refused         bool
	}{
		"require, no key":        {"origin/main", "", "", true, true},
		"require, pinned key":    {"origin/main", "", "abc123", true, false},
		"report only, no key":    {"origin/main", "", "", false, false},
		"range, require, no key": {"", "origin/main..HEAD", "", true, false},
		"require, no reference":  {"", "", "abc123", true, true},
	} {
		t.Run(name, func(t *testing.T) {
			msg := refuseReference(tc.against, tc.require, tc.rangeSpec, tc.keys, domain.ProofKeyCommit)
			if (msg != "") != tc.refused {
				t.Errorf("refused = %q, want refused %v", msg, tc.refused)
			}
		})
	}
	if msg := refuseReference("origin/main", true, "", "", domain.ProofKeyCommit); !strings.Contains(msg, "--key") {
		t.Errorf("the refusal must name --key: %q", msg)
	}
}

// Review of 7f3380da, (c): a comparison that could not be made is not "did
// not run a step": it has a reason and a text of its own.
func TestReasonHint_ReferenceUnavailableIsItsOwnReason(t *testing.T) {
	missing, unavailable := reasonHint(domain.ReasonReferenceSteps), reasonHint(domain.ReasonReferenceUnavailable)
	if missing == unavailable || strings.Contains(unavailable, "did not run") || !strings.Contains(unavailable, "comparison") {
		t.Errorf("hints: missing %q, unavailable %q", missing, unavailable)
	}
}

// A branch makes a step advisory that the target requires, and the step fails.
// verify names it, on one commit and in a range, and fails with the flag.
func TestVerifyReference_NamesAStepTheBranchMadeAdvisory(t *testing.T) {
	t.Setenv("WARDEN_CONFIG_DIR", t.TempDir())
	dir := gitRepo(t)
	config := func(unit, more string) string {
		return "commands:\n  unit: \"" + unit + "\"\nsteps:\n  pre_push: [credentials, unit]\n" + more
	}
	commit := func(yaml, message string) string {
		writeConfig(t, dir, yaml)
		gitHere(t, "add", ".warden.yaml")
		gitHere(t, "commit", "--no-verify", "-m", message)
		return gitHere(t, "rev-parse", "HEAD")
	}
	base := commit(config("true", ""), "the target's policy")
	gitHere(t, "branch", "target")
	head := commit(config("false", "advisory: [unit]\n"), "unit is advisory here")
	if code, out, errb := run("run", "pre-push", "--attest-only"); code != 0 && code != 4 {
		t.Fatalf("gate: %d %s %s", code, out, errb)
	}
	svc, err := newService(autoApprover{})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := svc.Repo().ReadNote(head)
	if err != nil || rec == nil {
		t.Fatalf("no note: %v", err)
	}
	const advice = "make it a normal step again, or change the rule on "
	onTarget := "unit is advisory in this change and required on target: " + advice + "target first"
	atBase := "the base " + short(base)
	byID := "unit is advisory in this change and required on " + atBase + ": " + advice + atBase + " first"
	for _, tc := range []struct {
		args []string
		code int
		says string
	}{
		{[]string{"verify", "--against", "target"}, 0, onTarget},
		{[]string{"verify", "--against", "target", "--require-reference-steps", "--key", rec.SignerFingerprint()}, 1, onTarget},
		{[]string{"verify", "--against", "target", "--json"}, 0, "\"listed_but_advisory\""},
		{[]string{"verify", "--range", base + ".." + head}, 0, byID},
		{[]string{"verify", "--range", base + ".." + head, "--require-reference-steps"}, 1, byID},
		{[]string{"verify", "--range", "target.." + head, "--require-reference-steps"}, 1, onTarget},
		{[]string{"verify", "--range", base + ".." + head, "--json"}, 0, "\"steps_listed_but_advisory\""},
	} {
		code, out, errb := run(tc.args...)
		if code != tc.code || !strings.Contains(out, tc.says) {
			t.Errorf("%v: exit %d, want %d and %q\n%s%s", tc.args, code, tc.code, tc.says, out, errb)
		}
		if strings.Contains(out, "run the checks") {
			t.Errorf("%v: running the same checks again changes nothing\n%s", tc.args, out)
		}
	}

	// The target decides. Once the step is advisory there, the same note passes.
	gitHere(t, "checkout", "-q", "target")
	target := commit(config("true", "advisory: [unit]\n"), "unit is advisory for everybody")
	gitHere(t, "checkout", "-q", "main")
	gitHere(t, "branch", "-f", "target", target)
	for _, args := range [][]string{
		{"verify", "--commit", head, "--against", "target", "--require-reference-steps", "--key", rec.SignerFingerprint()},
		{"verify", "--range", target + ".." + head, "--require-reference-steps"},
	} {
		if code, out, errb := run(args...); code != 0 || strings.Contains(out, "advisory") {
			t.Errorf("%v: exit %d, want 0 and no word on it\n%s%s", args, code, out, errb)
		}
	}
}
