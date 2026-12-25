package domain

import (
	"reflect"
	"testing"
)

// ADR 0007 amendment: what verify says about steps that were not executed now
// comes from the note's recorded outcomes, in the order the plan listed them.
func TestRunRecord_NotExecuted(t *testing.T) {
	rec := RunRecord{
		StepsRun: []StepName{"lint", "review", "test", "intent", "scan"},
		StepOutcomes: map[StepName]StepObservation{
			"lint":   {Outcome: StepExecuted},
			"review": {Outcome: StepSkipped},
			"test":   {Outcome: StepCached},
			"intent": {Outcome: StepSkipped},
			"scan":   {Outcome: StepPredicted},
		},
	}
	got := rec.NotExecuted()
	want := NotExecutedSteps{
		Recorded: true,
		Skipped:  []StepName{"review", "intent"},
		Reused:   []ReusedStep{{Step: "test", Outcome: StepCached}, {Step: "scan", Outcome: StepPredicted}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("NotExecuted = %+v\nwant %+v", got, want)
	}
}

// A note written before outcomes were recorded says nothing about them: it is
// "not recorded", never "nothing skipped".
func TestRunRecord_NotExecutedWithoutOutcomes(t *testing.T) {
	rec := RunRecord{StepsRun: []StepName{"lint", "review"}}
	if got := rec.NotExecuted(); got.Recorded || got.Skipped != nil || got.Reused != nil {
		t.Errorf("a note without outcomes: %+v", got)
	}
}

// A step the plan listed but that has no recorded outcome never reached the
// run (a gate that stopped before it): it is reported as missing, not as run.
func TestRunRecord_NotExecutedNamesAListedStepWithNoOutcome(t *testing.T) {
	rec := RunRecord{
		StepsRun:     []StepName{"lint", "review"},
		StepOutcomes: map[StepName]StepObservation{"lint": {Outcome: StepExecuted}},
	}
	if got := rec.NotExecuted(); !reflect.DeepEqual(got.Unobserved, []StepName{"review"}) {
		t.Errorf("a listed step with no outcome: %+v", got)
	}
}
