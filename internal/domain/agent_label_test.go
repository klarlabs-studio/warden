package domain

import "testing"

// #532: an agent that ran and exited 0 is labeled "ran, no verdict read" on
// the text surfaces, never "passed"; nothing that carries a value changes.
func TestStepResult_LabelForAnAgentThatRan(t *testing.T) {
	agent := StepResult{Step: StepReview, Status: StepPass, Agent: "claude"}
	if got, ok := agent.Label(); !ok || got != AgentRanLabel {
		t.Errorf("label = %q (%t), want %q", got, ok, AgentRanLabel)
	}
	if AgentRanLabel != "ran, no verdict read" {
		t.Errorf("wording = %q", AgentRanLabel)
	}
	// Values that reach JSON and the signed record stay what they were.
	if _, ok := agent.Note(); ok {
		t.Error("an agent that ran gained an outcome note: JSON step_outcomes would change")
	}
	if agent.ObservedOutcome() != StepExecuted {
		t.Errorf("observed outcome = %s, want executed", agent.ObservedOutcome())
	}
	for _, tc := range []struct {
		name string
		res  StepResult
		want string
	}{
		{"a command step", StepResult{Step: StepLint, Status: StepPass}, ""},
		{"a skipped agent step keeps its note", StepResult{Step: StepReview, Status: StepPass, Outcome: StepSkipped, OutcomeReason: "no agent configured"}, "skipped, no agent configured"},
		{"a failed agent step is a failure, not a label", StepResult{Step: StepReview, Status: StepFail, Agent: "claude"}, ""},
	} {
		got, _ := tc.res.Label()
		if got != tc.want {
			t.Errorf("%s: label = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestRun_StepLabels(t *testing.T) {
	run := NewRun("run_1", PrePush, ResolvedPolicy{Steps: []StepName{"lint", "review", "document"}}, "main")
	_ = run.RecordStep(StepResult{Step: "lint", Status: StepPass})
	_ = run.RecordStep(StepResult{Step: "review", Status: StepPass, Agent: "codex"})
	_ = run.RecordStep(StepResult{Step: "document", Status: StepPass, Outcome: StepSkipped, OutcomeReason: "no agent configured"})
	labels := run.StepLabels()
	if labels["review"] != AgentRanLabel || labels["document"] != "skipped, no agent configured" {
		t.Errorf("labels = %v", labels)
	}
	if _, ok := labels["lint"]; ok {
		t.Errorf("a command step got a label: %v", labels)
	}
	if got, want := DescribeSteps(run.Policy().Steps, labels), "lint; review: ran, no verdict read; document: skipped, no agent configured"; got != want {
		t.Errorf("DescribeSteps = %q, want %q", got, want)
	}
	// The JSON-bound notes are unchanged: only the skipped step is there.
	if notes := run.StepNotes(); len(notes) != 1 {
		t.Errorf("StepNotes = %v, want only the skipped step", notes)
	}
	if obs := run.StepOutcomes()["review"]; obs.Outcome != StepExecuted || obs.Agent != "codex" {
		t.Errorf("signed outcome = %+v, want executed by codex", obs)
	}
}
