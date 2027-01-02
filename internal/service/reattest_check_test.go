package service

import (
	"context"
	"os"
	"path/filepath"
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
	res := check(t, f, ReattestCheckOptions{Runner: "golden", Tree: other})
	why := whyNot(res)
	if res.Would || res.CouldNotTell || !strings.Contains(why, shortSHA(other)) || !strings.Contains(why, shortSHA(own)) {
		t.Errorf("would = %v, could not tell = %v, why = %q", res.Would, res.CouldNotTell, why)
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

// unknown is why the check could not tell.
func unknown(res ReattestCheckResult) string {
	var out []string
	for _, c := range res.Conditions {
		if c.State == "could not tell" {
			out = append(out, c.Name+": "+c.Why)
		}
	}
	return strings.Join(out, "; ")
}

func mustBeUnknown(t *testing.T, res ReattestCheckResult, fetch string) {
	t.Helper()
	if res.Would || !res.CouldNotTell || whyNot(res) != "" || !strings.Contains(unknown(res), fetch) {
		t.Errorf("want could not tell with %q: would = %v, could not tell = %v, not met %q, unknown %q",
			fetch, res.Would, res.CouldNotTell, whyNot(res), unknown(res))
	}
}

// reattest takes the first noted commit with the tree, not the head it was
// thinking of: after a rewording both are noted, and one note has no scope.
func TestReattestCheck_JudgesTheNoteReattestWouldTake(t *testing.T) {
	f := beforeMerge(t, true)
	again := gitIn(t, f.dir, "commit-tree", f.p+"^{tree}", "-p", f.p+"^", "-m", "feat: reworded")
	gitIn(t, f.dir, "checkout", "-q", "--detach", again)
	saved := f.svc.runner.Settings
	f.svc.runner.Settings.AttestOnly, f.svc.runner.Settings.KeepNoteLocal = true, true
	if _, err := f.svc.runner.Run(context.Background(), domain.PrePush); err != nil {
		t.Fatal(err)
	}
	f.svc.runner.Settings = saved
	gitIn(t, f.dir, "checkout", "-q", "-")
	noted, err := f.svc.repo.NotedCommits()
	if err != nil {
		t.Fatal(err)
	}
	first := noted[slices.IndexFunc(noted, func(c string) bool { return c == f.p || c == again })]
	for _, head := range []string{f.p, again} {
		res, err := f.svc.ReattestCheck(context.Background(), head, ReattestCheckOptions{Runner: "golden"})
		if err != nil {
			t.Fatal(err)
		}
		if res.Carries != first || res.Would != (first == f.p) {
			t.Errorf("head %s: carries %s would = %v, want %s, %v", shortSHA(head), shortSHA(res.Carries), res.Would, shortSHA(first), first == f.p)
		}
		said := slices.ContainsFunc(res.Conditions, func(c ReattestCondition) bool { return strings.Contains(c.Why, shortSHA(first)) })
		if head != first && !said {
			t.Errorf("head %s: nothing says reattest takes %s: %+v", shortSHA(head), shortSHA(first), res.Conditions)
		}
	}
}

func TestReattestCheck_WhatThisCloneCannotReadIsNeverNo(t *testing.T) {
	t.Run("a missing file of the head", func(t *testing.T) {
		f := beforeMerge(t, true)
		f.svc.runner.RunnerIdentity = saidRunner("golden")
		blob := gitIn(t, f.dir, "rev-parse", f.p+":f.txt")
		if err := os.Remove(filepath.Join(f.dir, ".git", "objects", blob[:2], blob[2:])); err != nil {
			t.Fatal(err)
		}
		mustBeUnknown(t, check(t, f, ReattestCheckOptions{}), "git archive")
	})
	t.Run("a tree or commit id it does not hold", func(t *testing.T) {
		f := beforeMerge(t, true)
		id := strings.Repeat("a", 40)
		mustBeUnknown(t, check(t, f, ReattestCheckOptions{Runner: "golden", Tree: id}), "git fetch origin "+id)
	})
	t.Run("notes only the remote has", func(t *testing.T) {
		f := beforeMerge(t, true)
		bare := filepath.Join(t.TempDir(), "remote.git")
		gitIn(t, f.dir, "init", "-q", "--bare", bare)
		gitIn(t, f.dir, "remote", "add", "origin", bare)
		gitIn(t, f.dir, "push", "-q", "--no-verify", "origin", "refs/notes/warden:refs/notes/warden")
		gitIn(t, f.dir, "update-ref", "-d", "refs/notes/warden")
		mustBeUnknown(t, check(t, f, ReattestCheckOptions{Runner: "golden"}), "git fetch origin refs/notes/warden:refs/notes/warden")
		gitIn(t, f.dir, "fetch", "-q", "origin", "refs/notes/warden:refs/notes/warden")
		if res := check(t, f, ReattestCheckOptions{Runner: "golden"}); !res.Would {
			t.Errorf("after the fetch: %q %q", whyNot(res), unknown(res))
		}
	})
}
