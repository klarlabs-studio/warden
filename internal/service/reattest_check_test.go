package service

import (
	"context"
	"slices"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

type saidRunner string

func (r saidRunner) Identity(context.Context, string) (string, error) { return string(r), nil }

// beforeMerge is a proven head P and a default branch the merge has not
// reached yet.
func beforeMerge(t *testing.T, scope bool) *rerunFixture {
	t.Helper()
	f := newRerunFixture(t, rerunConfig, "feat: squashed", nil, scope)
	gitIn(t, f.dir, "reset", "-q", "--hard", "HEAD^")
	gitIn(t, f.dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	return f
}

// cloneState is everything a check must leave as it was.
func cloneState(t *testing.T, dir string) string {
	t.Helper()
	return gitIn(t, dir, "for-each-ref") + "\n" + gitIn(t, dir, "worktree", "list") + "\n" +
		gitIn(t, dir, "status", "--porcelain")
}

func check(t *testing.T, f *rerunFixture, opts ReattestCheckOptions) ReattestCheckResult {
	t.Helper()
	before := cloneState(t, f.dir)
	res, err := f.svc.ReattestCheck(context.Background(), f.p, opts)
	if err != nil {
		t.Fatal(err)
	}
	if after := cloneState(t, f.dir); after != before {
		t.Errorf("the check changed the clone:\n%s\n---\n%s", before, after)
	}
	return res
}

func whyNot(res ReattestCheckResult) string {
	var out []string
	for _, c := range res.Conditions {
		if c.State == "not met" {
			out = append(out, c.Name+": "+c.Why)
		}
	}
	return strings.Join(out, "; ")
}

func TestReattestCheck_AnotherRunnerIsNamedAndNothingIsWritten(t *testing.T) {
	f := beforeMerge(t, true)
	f.svc.runner.RunnerIdentity = saidRunner("laptop")
	res := check(t, f, ReattestCheckOptions{})
	if res.Would || !strings.Contains(whyNot(res), "the runner is laptop here, not golden") {
		t.Errorf("would = %v, why = %q", res.Would, whyNot(res))
	}
}

func TestReattestCheck_AMatchingHeadListsTheStepsItWouldRunAgain(t *testing.T) {
	f := beforeMerge(t, true)
	f.svc.runner.RunnerIdentity = saidRunner("golden")
	tree := gitIn(t, f.dir, "rev-parse", f.p+"^{tree}")
	res := check(t, f, ReattestCheckOptions{Tree: tree})
	if !res.Would || !slices.Equal(res.Steps, []domain.StepName{"commit-msg"}) {
		t.Fatalf("would = %v, steps = %v, why = %q", res.Would, res.Steps, whyNot(res))
	}
	for _, c := range res.Conditions {
		if c.State != "met" {
			t.Errorf("%s: %s (%s)", c.Name, c.State, c.Why)
		}
	}
	// A declared runner answers as the setting does.
	f.svc.runner.RunnerIdentity = nil
	if res := check(t, f, ReattestCheckOptions{Runner: "golden"}); !res.Would {
		t.Errorf("--runner golden: %q", whyNot(res))
	}
}

func TestReattestCheck_WithoutATreeThatConditionIsNotChecked(t *testing.T) {
	f := beforeMerge(t, true)
	res := check(t, f, ReattestCheckOptions{Runner: "golden"})
	i := slices.IndexFunc(res.Conditions, func(c ReattestCondition) bool { return c.Name == "tree" })
	if !res.Would || i < 0 || res.Conditions[i].State != "not checked" {
		t.Errorf("want a pass that says the tree was not checked: %+v", res)
	}
}

func TestReattestCheck_AnotherTreeNamesBoth(t *testing.T) {
	f := beforeMerge(t, true)
	own := gitIn(t, f.dir, "rev-parse", f.p+"^{tree}")
	other := gitIn(t, f.dir, "rev-parse", "HEAD^{tree}")
	for _, tree := range []string{other, strings.Repeat("a", 40)} {
		res := check(t, f, ReattestCheckOptions{Runner: "golden", Tree: tree})
		why := whyNot(res)
		if res.Would || !strings.Contains(why, shortSHA(tree)) || !strings.Contains(why, shortSHA(own)) {
			t.Errorf("tree %s: would = %v, why = %q", tree, res.Would, why)
		}
	}
}

// The reasons are reattest's own.
func TestReattestCheck_RefusesAsReattestWould(t *testing.T) {
	t.Run("no tree scope", func(t *testing.T) {
		f := beforeMerge(t, false)
		res := check(t, f, ReattestCheckOptions{Runner: "golden"})
		if res.Would || !strings.Contains(whyNot(res), "the source run has no tree scope") {
			t.Errorf("would = %v, why = %q", res.Would, whyNot(res))
		}
	})
	t.Run("a note no trusted key signed", func(t *testing.T) {
		f := beforeMerge(t, true)
		commitConfig(t, f.dir, rerunConfig+"trusted_keys: [\"0000000000000000\"]\n", "chore: pin another key")
		res := check(t, f, ReattestCheckOptions{Runner: "golden"})
		if res.Would || !strings.Contains(whyNot(res), "no trusted key") {
			t.Errorf("would = %v, why = %q", res.Would, whyNot(res))
		}
	})
	t.Run("no note", func(t *testing.T) {
		f := beforeMerge(t, true)
		gitIn(t, f.dir, "notes", "--ref=warden", "remove", f.p)
		res := check(t, f, ReattestCheckOptions{Runner: "golden"})
		if res.Would || !strings.Contains(whyNot(res), "no note") {
			t.Errorf("would = %v, why = %q", res.Would, whyNot(res))
		}
	})
}
