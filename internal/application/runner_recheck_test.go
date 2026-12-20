package application

import (
	"context"
	"slices"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// ADR 0013 §3: a re-attestation re-runs only the commit-scoped steps S
// against C, with C's change measured from its trusted base, and the rules
// matched on the reviewed branch.

func withConfig(r *Runner, cfg domain.Config) {
	r.ConfigAt = func(string) (domain.Config, error) { return cfg, nil }
}

func TestRunner_OnlyStepsRunsAndRecordsThoseAlone(t *testing.T) {
	r, git, _, _ := newCommitRunner(t, "m1")
	r.Settings.OnlySteps = []domain.StepName{"lint"}
	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != domain.OutcomePassed || !git.wroteNote {
		t.Fatalf("outcome %s, note written %v", res.Outcome, git.wroteNote)
	}
	if !slices.Equal(git.note.StepsRun, []domain.StepName{"lint"}) {
		t.Errorf("note StepsRun = %v, want only [lint]", git.note.StepsRun)
	}
	if !slices.Equal(res.Policy.Steps, []domain.StepName{"lint"}) {
		t.Errorf("the run planned %v, want only [lint]", res.Policy.Steps)
	}
}

func TestRunner_OnlyStepsRefusesAStepThePolicyDoesNotPlan(t *testing.T) {
	r, git, _, _ := newCommitRunner(t, "m1")
	r.Settings.OnlySteps = []domain.StepName{"lint", "scan"}
	if _, err := r.Run(context.Background(), domain.PrePush); err == nil {
		t.Fatal("a step the policy does not plan for this commit must refuse the run")
	}
	if git.wroteNote {
		t.Error("a refused run wrote a note")
	}
}

func TestRunner_DiffBaseMeasuresTheChangeFromIt(t *testing.T) {
	r, git, _, _ := newCommitRunner(t, "m1")
	r.Settings.DiffBase = "b0"
	if _, err := r.Run(context.Background(), domain.PrePush); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(git.diffsBetween, []string{"b0..m1"}) {
		t.Errorf("diff measured as %v, want [b0..m1]", git.diffsBetween)
	}
	if len(git.mergeBasesOf) != 0 || len(git.mergeBaseRefs) != 0 {
		t.Errorf("the remote branch's merge base was consulted: %v %v", git.mergeBasesOf, git.mergeBaseRefs)
	}
}

func TestRunner_PolicyBranchMatchesTheRules(t *testing.T) {
	r, git, _, _ := newCommitRunner(t, "m1")
	cfg := prePushCfg()
	cfg.Rules = []domain.Rule{{Match: domain.Match{Branch: "main"}, Then: domain.Then{Steps: map[string]domain.StepEdit{"pre_push": {Add: []domain.StepName{"scan"}}}}}}
	withConfig(r, cfg)
	r.Settings.PolicyBranch = "main"
	r.Settings.OnlySteps = []domain.StepName{"scan"}
	if _, err := r.Run(context.Background(), domain.PrePush); err != nil {
		t.Fatalf("scan is planned on main, where the commit landed: %v", err)
	}
	if !slices.Equal(git.note.StepsRun, []domain.StepName{"scan"}) {
		t.Errorf("note StepsRun = %v, want [scan]", git.note.StepsRun)
	}
}

func TestRunner_RecheckSettingsNeedANamedAttestOnlyCommit(t *testing.T) {
	for name, set := range map[string]func(*Settings){
		"only steps":    func(s *Settings) { s.OnlySteps = []domain.StepName{"lint"} },
		"diff base":     func(s *Settings) { s.DiffBase = "b0" },
		"policy branch": func(s *Settings) { s.PolicyBranch = "main" },
	} {
		t.Run(name, func(t *testing.T) {
			r, git, _, _ := newCommitRunner(t, "m1")
			r.Settings.Commit = ""
			set(&r.Settings)
			if _, err := r.Run(context.Background(), domain.PrePush); err == nil {
				t.Error("a recheck setting on an ordinary push must refuse the run")
			}
			if git.wroteNote {
				t.Error("a refused run wrote a note")
			}
		})
	}
}
