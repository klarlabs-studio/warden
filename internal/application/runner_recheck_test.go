package application

import (
	"context"
	"errors"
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

// ComposeRecord adds the re-attestation's fields under the run's own
// signature: the note reattest writes is the re-run's record of C, composed.
func TestRunner_ComposeRecordIsInsideTheSignature(t *testing.T) {
	r, git, _, _ := newCommitRunner(t, "m1")
	r.Settings.OnlySteps = []domain.StepName{"lint"}
	r.Settings.ComposeRecord = func(rec *domain.RunRecord) error {
		rec.ReattestedFrom, rec.Rechecked, rec.RecheckBase = "p1", []domain.StepName{"lint"}, "b0"
		return nil
	}
	if _, err := r.Run(context.Background(), domain.PrePush); err != nil {
		t.Fatal(err)
	}
	n := git.note
	if n.ReattestedFrom != "p1" || !slices.Equal(n.Rechecked, []domain.StepName{"lint"}) || n.RecheckBase != "b0" {
		t.Fatalf("composed fields missing from the note: %+v", n)
	}
	if !n.VerifySignature() || !n.Attests("m1") {
		t.Error("the composed note must be signed over its composed fields and attest the commit")
	}
}

func TestRunner_ComposeRecordRefusalWritesNothing(t *testing.T) {
	r, git, _, _ := newCommitRunner(t, "m1")
	r.Settings.ComposeRecord = func(*domain.RunRecord) error { return errors.New("the source note changed") }
	if _, err := r.Run(context.Background(), domain.PrePush); err == nil {
		t.Fatal("a refused composition must fail the run")
	}
	if git.wroteNote {
		t.Error("a refused composition wrote a note")
	}
}

// An unsigned composed note would pass an older verifier's unpinned check
// on Attests alone: a recheck run that cannot sign writes nothing.
func TestRunner_ComposedRecordMustBeSigned(t *testing.T) {
	r, git, _, _ := newCommitRunner(t, "m1")
	r.Signer = nil
	r.Settings.ComposeRecord = func(rec *domain.RunRecord) error { rec.Rechecked = []domain.StepName{"lint"}; return nil }
	if _, err := r.Run(context.Background(), domain.PrePush); err == nil {
		t.Fatal("an unsigned rechecked note must refuse the run")
	}
	if git.wroteNote {
		t.Error("an unsigned rechecked note was written")
	}
}

func TestRunner_KeepNoteLocal(t *testing.T) {
	r, git, _, _ := newCommitRunner(t, "m1")
	r.Settings.KeepNoteLocal = true
	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if !git.wroteNote || git.notesPushed || res.Provenance != "local" {
		t.Errorf("wrote %v, pushed %v, provenance %q: want a local note only", git.wroteNote, git.notesPushed, res.Provenance)
	}
}
