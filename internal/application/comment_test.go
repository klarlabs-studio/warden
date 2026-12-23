package application

import (
	"context"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

func TestPRComment(t *testing.T) {
	base := RunResult{
		Outcome: domain.OutcomePassed,
		Policy:  domain.ResolvedPolicy{Steps: []domain.StepName{"test", "lint"}},
		Record:  &domain.RunRecord{RunID: "run_42", PublicKey: "", Signature: ""},
	}

	t.Run("clean run, unsigned", func(t *testing.T) {
		out := prComment(base, "feature/x")
		for _, want := range []string{commentMarker, "Warden gate passed", "`feature/x`", "**2 steps**", "`test`, `lint`", "run_42", "unsigned", "No findings"} {
			if !strings.Contains(out, want) {
				t.Errorf("comment missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("signed run with findings", func(t *testing.T) {
		res := base
		res.Findings = []domain.Finding{
			{Severity: domain.SeverityHigh, File: "auth/token.go", Line: 42, Message: "unchecked error"},
			{Severity: domain.SeverityLow, Message: "no location"},
		}
		// A signed record: fingerprint is derived from the public key; Signed()
		// keys off a non-empty signature.
		res.Record = &domain.RunRecord{RunID: "run_7", PublicKey: signedPubKey, Signature: "c2ln"}

		out := prComment(res, "main")
		if !strings.Contains(out, "signed by `"+domain.KeyFingerprint(signedPubKey)+"`") {
			t.Errorf("expected signer fingerprint line:\n%s", out)
		}
		for _, want := range []string{"**Findings (2):**", "auth/token.go:42", "unchecked error", "[low]"} {
			if !strings.Contains(out, want) {
				t.Errorf("comment missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("an advisory step is neither run nor passed", func(t *testing.T) {
		res := base
		res.Policy = domain.ResolvedPolicy{Steps: []domain.StepName{"lint", "review"}}
		res.StepNotes = map[domain.StepName]domain.OutcomeNote{"review": {Outcome: domain.StepAdvisory}}
		out := prComment(res, "b")
		for _, want := range []string{"after running **1 step**: `lint`.", "Advisory, not part of the gate: `review`."} {
			if !strings.Contains(out, want) {
				t.Errorf("comment missing %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, "Passed without running") {
			t.Errorf("an advisory step listed as passed:\n%s", out)
		}
	})

	t.Run("a skipped step is not counted as run", func(t *testing.T) {
		res := base
		res.Policy = domain.ResolvedPolicy{Steps: []domain.StepName{"lint", "review"}}
		res.StepNotes = map[domain.StepName]domain.OutcomeNote{"review": {Outcome: domain.StepSkipped, Reason: "no agent configured"}}
		out := prComment(res, "b")
		for _, want := range []string{"after running **1 step**: `lint`.", "Passed without running:", "- `review`: **skipped** — no agent configured"} {
			if !strings.Contains(out, want) {
				t.Errorf("comment missing %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, "`lint`, `review`") {
			t.Errorf("review listed among the steps that ran:\n%s", out)
		}
	})

	t.Run("single step is not pluralized", func(t *testing.T) {
		res := base
		res.Policy = domain.ResolvedPolicy{Steps: []domain.StepName{"lint"}}
		if out := prComment(res, "b"); !strings.Contains(out, "**1 step**") {
			t.Errorf("expected singular step count:\n%s", out)
		}
	})
}

// signedPubKey is a valid base64 ed25519 public key (32 bytes) for exercising
// the signer-fingerprint rendering without generating one at test time.
const signedPubKey = "xol0IZ6xoITku5FmxybGmtUoka9JwsZ/l9qEb5enqM8="

func TestStatusDescription_QualifiesSkippedSteps(t *testing.T) {
	run := domain.NewRun("run_1", domain.PrePush, domain.ResolvedPolicy{Steps: []domain.StepName{"lint", "review"}}, "main")
	_ = run.RecordStep(domain.StepResult{Step: "lint", Status: domain.StepPass})
	_ = run.RecordStep(domain.StepResult{Step: "review", Status: domain.StepPass, Outcome: domain.StepSkipped, OutcomeReason: "no agent configured"})
	if got, want := statusDescription(run, nil), "warden gate passed (lint; review: skipped, no agent configured)"; got != want {
		t.Errorf("statusDescription = %q, want %q", got, want)
	}
}

// #532: an agent step that ran is described as "ran, no verdict read" in
// the status, never listed beside lint as if it had passed.
func TestStatusDescription_AgentThatRanHasNoVerdict(t *testing.T) {
	run := domain.NewRun("run_1", domain.PrePush, domain.ResolvedPolicy{Steps: []domain.StepName{"lint", "review"}}, "main")
	_ = run.RecordStep(domain.StepResult{Step: "lint", Status: domain.StepPass})
	_ = run.RecordStep(domain.StepResult{Step: "review", Status: domain.StepPass, Agent: "claude"})
	if got, want := statusDescription(run, nil), "warden gate passed (lint; review: ran, no verdict read)"; got != want {
		t.Errorf("statusDescription = %q, want %q", got, want)
	}
}

func TestPRComment_AgentThatRanHasNoVerdict(t *testing.T) {
	res := RunResult{
		Outcome:    domain.OutcomePassed,
		Policy:     domain.ResolvedPolicy{Steps: []domain.StepName{"lint", "review"}},
		StepLabels: map[domain.StepName]string{"review": domain.AgentRanLabel},
	}
	out := prComment(res, "b")
	if !strings.Contains(out, "`review` (ran, no verdict read)") {
		t.Errorf("comment does not qualify the agent step:\n%s", out)
	}
}

func TestReusedStatusDescription_AgentThatRanHasNoVerdict(t *testing.T) {
	rec := &domain.RunRecord{StepsRun: []domain.StepName{"lint", "review"}, StepOutcomes: map[domain.StepName]domain.StepObservation{
		"lint": {Outcome: domain.StepExecuted}, "review": {Outcome: domain.StepExecuted, Agent: "claude"},
	}}
	if got := reusedStatusDescription(rec); !strings.Contains(got, "review: ran, no verdict read") {
		t.Errorf("reused description = %q", got)
	}
}

// #532: the runner hands the labels to every surface, and the JSON-bound
// notes still leave an agent step that ran out.
func TestRunner_AgentThatRanIsLabeledNotNoted(t *testing.T) {
	wt := &fakeWorktree{dir: "/wt", headSHA: "sha1"}
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: wt}
	cfg := prePushCfg()
	cfg.Steps["pre_push"] = []domain.StepName{domain.StepLint, domain.StepReview}
	k := &fakeKernel{results: map[domain.StepName]domain.StepResult{
		domain.StepReview: {Step: domain.StepReview, Status: domain.StepPass, Agent: "claude"},
	}}
	res, err := newRunner(t, git, k, fakeApprover{approve: true}, cfg).Run(context.Background(), domain.PrePush)
	if err != nil || res.Outcome != domain.OutcomePassed {
		t.Fatalf("outcome %s, err %v", res.Outcome, err)
	}
	if res.StepLabels[domain.StepReview] != domain.AgentRanLabel {
		t.Errorf("labels = %v", res.StepLabels)
	}
	if _, ok := res.StepNotes[domain.StepReview]; ok {
		t.Errorf("the JSON-bound notes changed: %v", res.StepNotes)
	}
}
