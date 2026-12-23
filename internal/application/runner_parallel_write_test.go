package application

import (
	"context"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

func snap(head string, paths map[string]domain.SnapshotEntry) domain.WorktreeSnapshot {
	return domain.WorktreeSnapshot{Head: head, Paths: paths}
}

// #535: steps that share the canonical worktree in a parallel batch are
// checked for writes, once before and once after the batch.
func TestRunner_ParallelBatchWrites(t *testing.T) {
	clean := snap("h1", nil)
	untracked := snap("h1", map[string]domain.SnapshotEntry{"state.txt": {State: "? stamp-a"}})
	tracked := snap("h1", map[string]domain.SnapshotEntry{"main.go": {Tracked: true, State: ".M stamp-b"}})
	run := func(t *testing.T, snapshots []domain.WorktreeSnapshot, diff string, fail domain.StepName, steps ...domain.StepName) (*fakeWorktree, *fakeGit, RunResult, error) {
		t.Helper()
		wt := &fakeWorktree{dir: "/wt", headSHA: "sha1", diffSince: diff, snapshots: snapshots}
		git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: wt}
		outcomes := map[domain.StepName]domain.StepStatus{}
		if fail != "" {
			outcomes[fail] = domain.StepFail
		}
		cfg := prePushCfg()
		if len(steps) > 0 {
			cfg.Steps["pre_push"] = steps
		}
		r := newRunner(t, git, &fakeKernel{outcomes: outcomes}, fakeApprover{approve: true}, cfg)
		res, err := r.Run(context.Background(), domain.PrePush)
		return wt, git, res, err
	}
	warning := func(res RunResult) string {
		for _, w := range res.Warnings {
			if strings.Contains(w, "ran in parallel in one worktree") {
				return w
			}
		}
		return ""
	}
	refusal := func(res RunResult, err error) string {
		msg := res.Message
		if err != nil {
			msg += " " + err.Error()
		}
		return msg
	}

	t.Run("an untracked write warns and the push still passes", func(t *testing.T) {
		wt, _, res, err := run(t, []domain.WorktreeSnapshot{clean, untracked}, "", "")
		if err != nil || res.Outcome != domain.OutcomePassed {
			t.Fatalf("outcome %s, err %v", res.Outcome, err)
		}
		w := warning(res)
		for _, want := range []string{"lint, test", "state.txt", "writes:", "parallel: false"} {
			if !strings.Contains(w, want) {
				t.Errorf("warning lacks %q: %q", want, w)
			}
		}
		if wt.snapshotCalls != 2 {
			t.Errorf("%d snapshots, want one before and one after the batch", wt.snapshotCalls)
		}
	})
	t.Run("a failing shared step gets the hint beside its failure", func(t *testing.T) {
		_, _, res, err := run(t, []domain.WorktreeSnapshot{clean, untracked}, "", domain.StepTest)
		if err != nil || res.Outcome != domain.OutcomeFailed {
			t.Fatalf("outcome %s, err %v", res.Outcome, err)
		}
		if w := warning(res); !strings.Contains(w, "may be why test failed") {
			t.Errorf("no hint beside the failure: %q", w)
		}
	})
	t.Run("a failing step in its own clone is not named as the race's victim", func(t *testing.T) {
		_, _, res, _ := run(t, []domain.WorktreeSnapshot{clean, untracked}, "", "review", "review", domain.StepTest, domain.StepLint)
		w := warning(res)
		if w == "" || strings.Contains(w, "review") {
			t.Errorf("warning %q: want one, naming no cloned step", w)
		}
	})
	t.Run("a step that commits moves HEAD, which is named, and the push still passes", func(t *testing.T) {
		_, _, res, err := run(t, []domain.WorktreeSnapshot{clean, snap("h2", nil)}, "", "")
		if err != nil || res.Outcome != domain.OutcomePassed || !strings.Contains(warning(res), "moved HEAD") {
			t.Fatalf("outcome %s, err %v, warning %q", res.Outcome, err, warning(res))
		}
	})
	t.Run("at pre-push the refusal names only the files still dirty", func(t *testing.T) {
		two := snap("h1", map[string]domain.SnapshotEntry{"main.go": {Tracked: true, State: ".M a"}, "undone.go": {Tracked: true, State: ".M b"}})
		atPush := snap("h1", map[string]domain.SnapshotEntry{"main.go": {Tracked: true, State: ".M a"}})
		_, git, res, err := run(t, []domain.WorktreeSnapshot{clean, two, atPush}, "PATCH", "")
		msg := refusal(res, err)
		for _, want := range []string{"refusing to attest uncommitted changes", "lint, test", "main.go"} {
			if !strings.Contains(msg, want) {
				t.Errorf("refusal lacks %q: %q", want, msg)
			}
		}
		if strings.Contains(msg, "undone.go") {
			t.Errorf("the refusal names a file a later step restored: %q", msg)
		}
		if git.pushed {
			t.Error("a dirty tree was pushed")
		}
	})
	t.Run("at pre-push a refusal with none of those files left is today's plain one", func(t *testing.T) {
		_, _, res, err := run(t, []domain.WorktreeSnapshot{clean, tracked, clean}, "PATCH", "")
		msg := refusal(res, err)
		if !strings.Contains(msg, "refusing to attest uncommitted changes in the validated worktree") || strings.Contains(msg, "ran in parallel") {
			t.Errorf("refusal = %q, want the plain one", msg)
		}
	})
	t.Run("at pre-push a tracked write a later step undid only warns", func(t *testing.T) {
		_, _, res, err := run(t, []domain.WorktreeSnapshot{clean, tracked}, "", "")
		if err != nil || res.Outcome != domain.OutcomePassed || !strings.Contains(warning(res), "main.go") {
			t.Fatalf("outcome %s, err %v, warning %q", res.Outcome, err, warning(res))
		}
	})
	t.Run("a tracked write beside a failing step leaves the failure and adds the hint", func(t *testing.T) {
		_, _, res, err := run(t, []domain.WorktreeSnapshot{clean, tracked}, "", domain.StepTest)
		if err != nil || res.Outcome != domain.OutcomeFailed || !strings.Contains(warning(res), "main.go") {
			t.Fatalf("outcome %s, err %v, warning %q", res.Outcome, err, warning(res))
		}
	})
	t.Run("nothing written, nothing said", func(t *testing.T) {
		_, _, res, err := run(t, []domain.WorktreeSnapshot{clean, clean}, "", "")
		if err != nil || warning(res) != "" {
			t.Fatalf("err %v, warning %q", err, warning(res))
		}
	})
	t.Run("a step alone in its batch is not checked", func(t *testing.T) {
		wt, _, _, err := run(t, []domain.WorktreeSnapshot{clean, untracked}, "", "", domain.StepTest)
		if err != nil || wt.snapshotCalls != 0 {
			t.Fatalf("err %v, %d snapshots", err, wt.snapshotCalls)
		}
	})
	t.Run("one shared step beside a cloned writer is not checked", func(t *testing.T) {
		wt, _, _, err := run(t, []domain.WorktreeSnapshot{clean, untracked}, "", "", "review", domain.StepTest)
		if err != nil || wt.snapshotCalls != 0 {
			t.Fatalf("err %v, %d snapshots", err, wt.snapshotCalls)
		}
	})
}

// At pre-commit nothing that passes today may start failing: an undeclared
// fixer beside another step passes, warns, and its fixes are still handed
// back when the run is authorized to fix (#535).
func TestRunner_PreCommitParallelFixerStillPasses(t *testing.T) {
	tracked := snap("h1", map[string]domain.SnapshotEntry{"main.go": {Tracked: true, State: ".M stamp"}})
	wt := &fakeWorktree{dir: "/wt", headSHA: "sha1", diffSince: "PATCH", snapshots: []domain.WorktreeSnapshot{snap("h1", nil), tracked}}
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: wt}
	cfg := preCommitCfg()
	cfg.Steps["pre_commit"] = []domain.StepName{"fmt", "lint", "test"}
	cfg.Rules = []domain.Rule{{Match: domain.Match{}, Then: domain.Then{AutoFix: map[domain.StepName]int{"fmt": 1}}}}
	r := newRunner(t, git, &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}, fakeApprover{approve: true}, cfg)
	res, err := r.Run(context.Background(), domain.PreCommit)
	if err != nil || res.Outcome != domain.OutcomePassed {
		t.Fatalf("outcome %s, err %v", res.Outcome, err)
	}
	if res.FixPatch != "PATCH" {
		t.Errorf("fix patch = %q, want the fixes handed back", res.FixPatch)
	}
	found := false
	for _, w := range res.Warnings {
		found = found || (strings.Contains(w, "lint, test") && strings.Contains(w, "main.go"))
	}
	if !found {
		t.Errorf("no warning naming the batch and the file: %v", res.Warnings)
	}
}
