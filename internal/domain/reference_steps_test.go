package domain

import (
	"reflect"
	"testing"
)

// refPolicy is a reference that runs lint and unit by command and review by
// an agent, plus rebase, whose work depends on the repository at run time.
func refPolicy() ResolvedPolicy {
	return ResolvedPolicy{
		Steps:         []StepName{"rebase", "lint", "unit", "review"},
		Commands:      map[string]string{"lint": "golangci-lint run", "unit": "go test ./..."},
		Agents:        map[StepName]string{"review": "claude"},
		AgentCommands: map[string]string{"claude": "claude -p"},
	}
}

func note(ran []StepName, outcomes map[StepName]StepOutcome) RunRecord {
	rec := RunRecord{StepsRun: ran}
	if outcomes != nil {
		rec.StepOutcomes = map[StepName]StepObservation{}
		for s, o := range outcomes {
			rec.StepOutcomes[s] = StepObservation{Outcome: o}
		}
	}
	return rec
}

// ADR 0020: a note's steps against the reference policy's. Missing keeps the
// reference's order; extra keeps the note's. Neither is a verdict.
func TestCompareToReference_ByName(t *testing.T) {
	for name, tc := range map[string]struct {
		reference, ran []StepName
		missing, extra []StepName
	}{
		"all run":         {[]StepName{"lint", "unit"}, []StepName{"lint", "unit"}, nil, nil},
		"one dropped":     {[]StepName{"lint", "unit", "e2e"}, []StepName{"lint", "e2e"}, []StepName{"unit"}, nil},
		"renamed":         {[]StepName{"lint", "unit"}, []StepName{"lint", "unit-tests"}, []StepName{"unit"}, []StepName{"unit-tests"}},
		"more than asked": {[]StepName{"lint"}, []StepName{"lint", "unit"}, nil, []StepName{"unit"}},
		"empty reference": {nil, []StepName{"lint"}, nil, []StepName{"lint"}},
	} {
		t.Run(name, func(t *testing.T) {
			got := CompareToReference(ResolvedPolicy{Steps: tc.reference}, note(tc.ran, nil))
			if !reflect.DeepEqual(got.Missing, tc.missing) || !reflect.DeepEqual(got.Extra, tc.extra) || got.OutcomesRecorded {
				t.Errorf("CompareToReference = %+v, want missing %v extra %v, outcomes not recorded", got, tc.missing, tc.extra)
			}
		})
	}
}

// Review of a6a58e8c, (2): where the note records outcomes, a step listed but
// skipped did not run. It is missing when the reference has something to
// execute for it (a command, an agent), and named as listed but skipped. A
// step the reference would skip too (no command, no agent, or rebase, whose
// work depends on the repository) is not missing. Unobserved counts as
// skipped; cached and predicted as run.
func TestCompareToReference_WithOutcomes(t *testing.T) {
	ran := []StepName{"rebase", "lint", "unit", "review"}
	for name, tc := range map[string]struct {
		outcomes map[StepName]StepOutcome
		missing  []StepName
		skipped  []StepName
	}{
		"all executed": {map[StepName]StepOutcome{"rebase": StepExecuted, "lint": StepExecuted, "unit": StepExecuted, "review": StepExecuted}, nil, nil},
		"unit's command emptied on the branch": {
			map[StepName]StepOutcome{"rebase": StepExecuted, "lint": StepExecuted, "unit": StepSkipped, "review": StepExecuted},
			[]StepName{"unit"}, []StepName{"unit"}},
		"review without an agent on the branch": {
			map[StepName]StepOutcome{"rebase": StepExecuted, "lint": StepExecuted, "unit": StepExecuted, "review": StepSkipped},
			[]StepName{"review"}, []StepName{"review"}},
		"rebase skipped is the repository's, not the policy's": {
			map[StepName]StepOutcome{"rebase": StepSkipped, "lint": StepExecuted, "unit": StepExecuted, "review": StepExecuted}, nil, nil},
		"unobserved counts as skipped": {
			map[StepName]StepOutcome{"rebase": StepExecuted, "lint": StepExecuted, "review": StepExecuted},
			[]StepName{"unit"}, []StepName{"unit"}},
		"cached and predicted count as run": {
			map[StepName]StepOutcome{"rebase": StepExecuted, "lint": StepCached, "unit": StepPredicted, "review": StepExecuted}, nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			got := CompareToReference(refPolicy(), note(ran, tc.outcomes))
			if !got.OutcomesRecorded || !reflect.DeepEqual(got.Missing, tc.missing) || !reflect.DeepEqual(got.ListedButSkipped, tc.skipped) {
				t.Errorf("CompareToReference = %+v, want missing %v, listed but skipped %v", got, tc.missing, tc.skipped)
			}
		})
	}
}

// A step the reference itself would skip is never missing for being
// skipped: the reference has no command for the built-in test and no agent
// for review.
func TestCompareToReference_ASkipTheReferenceSharesIsNotMissing(t *testing.T) {
	ref := ResolvedPolicy{Steps: []StepName{"lint", "test", "review"}, Commands: map[string]string{"lint": "x"}}
	got := CompareToReference(ref, note([]StepName{"lint", "test", "review"}, map[StepName]StepOutcome{"lint": StepExecuted, "test": StepSkipped, "review": StepSkipped}))
	if got.Missing != nil {
		t.Errorf("a skip the reference shares was named: %+v", got)
	}
}

// What the reference has to execute, by the same choice a gate makes for
// the step's implementation.
func TestResolvedPolicy_ConfiguredToExecute(t *testing.T) {
	p := refPolicy()
	p.Commands["intent"] = "make intent" // an agent step with a command of its own
	for step, want := range map[StepName]bool{
		"lint": true, "unit": true, "review": true, "intent": true,
		"test":        false, // a built-in shell step with no command
		"document":    false, // an agent step with no agent and no command
		"rebase":      false, // its work depends on the repository, not on policy
		"credentials": true,  // built in, always runs
		"custom":      true,  // a custom step with no command runs its binary
	} {
		if got := p.ConfiguredToExecute(step); got != want {
			t.Errorf("ConfiguredToExecute(%s) = %v, want %v", step, got, want)
		}
	}
	p.Workspaces = &ResolvedWorkspaces{Steps: map[StepName]PerWorkspaceStep{"unit": {Each: "go test"}}}
	if p.ConfiguredToExecute("unit") {
		t.Error("a per-workspace step runs only for what the change selects: not decidable from policy")
	}
}

// Review of 7f3380da, (d): a step the reference does not have that the note
// lists but skipped is not one the note ran: it is not extra.
func TestCompareToReference_ASkippedStepIsNotExtra(t *testing.T) {
	ref := ResolvedPolicy{Steps: []StepName{"lint"}, Commands: map[string]string{"lint": "x"}}
	got := CompareToReference(ref, note([]StepName{"lint", "review", "docs"}, map[StepName]StepOutcome{"lint": StepExecuted, "review": StepSkipped, "docs": StepExecuted}))
	if !reflect.DeepEqual(got.Extra, []StepName{"docs"}) {
		t.Errorf("extra = %v, want only the step that ran", got.Extra)
	}
	// Without outcomes nothing tells a skip from a run: by name.
	byName := CompareToReference(ref, note([]StepName{"lint", "review"}, nil))
	if !reflect.DeepEqual(byName.Extra, []StepName{"review"}) {
		t.Errorf("extra by name = %v", byName.Extra)
	}
}

// #567: only a built-in step whose skip the policy alone decides is named.
func TestNothingToRun(t *testing.T) {
	plain := ResolvedPolicy{Commands: map[string]string{"test": "true", "lint": " "}, Agents: map[StepName]string{StepIntent: "claude", StepDocument: "auto"}}
	workspaces := ResolvedPolicy{Workspaces: &ResolvedWorkspaces{Steps: map[StepName]PerWorkspaceStep{StepLint: {Each: "true"}}}}
	for _, tc := range []struct {
		policy ResolvedPolicy
		step   StepName
		want   string
	}{
		{plain, StepTest, ""},
		{plain, StepLint, "no command"},
		{plain, StepReview, "no agent"},
		{plain, StepIntent, ""},
		{plain, StepDocument, "no agent"}, // "auto" starts no agent
		{plain, StepRebase, ""},
		{plain, StepCredentials, ""},
		{plain, StepSecurityScan, ""}, // stops the gate instead
		{workspaces, StepLint, ""},
		{workspaces, StepTest, "no command"},
	} {
		if got := tc.policy.NothingToRun(tc.step); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.step, got, tc.want)
		}
	}
}

// An advisory step may have failed, so it does not meet what the reference
// requires. The evidence says so in every note, with outcomes or without.
func TestCompareToReference_AnAdvisoryStepMeetsNoRequirement(t *testing.T) {
	ran := []StepName{"lint", "unit"}
	for name, tc := range map[string]struct {
		change  func(*ResolvedPolicy)
		missing []StepName
	}{
		"the reference requires it":         {func(*ResolvedPolicy) {}, []StepName{"unit"}},
		"the reference has it advisory too": {func(p *ResolvedPolicy) { p.AdvisorySteps = map[StepName]bool{"unit": true} }, nil},
		"the reference does not have it":    {func(p *ResolvedPolicy) { p.Steps = []StepName{"lint"} }, nil},
		"the reference runs it by workspace": {func(p *ResolvedPolicy) {
			p.Workspaces = &ResolvedWorkspaces{Steps: map[StepName]PerWorkspaceStep{"unit": {}}}
		}, []StepName{"unit"}},
	} {
		ref := refPolicy()
		ref.Steps = ran
		tc.change(&ref)
		for _, recorded := range []bool{false, true} {
			rec := note(ran, nil)
			if recorded {
				rec = note(ran, map[StepName]StepOutcome{"lint": StepExecuted, "unit": StepAdvisory})
			}
			rec.Evidence = []EvidenceEntry{{Kind: "lint.pass"}, {Kind: "unit.advisory"}}
			got := CompareToReference(ref, rec)
			if !reflect.DeepEqual(got.Missing, tc.missing) || !reflect.DeepEqual(got.ListedButAdvisory, tc.missing) || got.ListedButSkipped != nil {
				t.Errorf("%s, outcomes recorded %v: %+v, want %v", name, recorded, got, tc.missing)
			}
		}
	}
	// The reference has no command for lint: it would skip the step itself.
	ref := ResolvedPolicy{Steps: []StepName{"lint"}}
	rec := note([]StepName{"lint"}, nil)
	rec.Evidence = []EvidenceEntry{{Kind: "lint.advisory"}}
	if got := CompareToReference(ref, rec); got.Missing != nil {
		t.Errorf("the reference has nothing to run for lint: %+v", got)
	}
}

// ADR 0013: a re-checked note lists only what it re-ran. A step it carries is
// judged on the original note, never on the new one's lack of outcomes.
func TestCompareToReference_CarriedStepsKeepTheirOutcome(t *testing.T) {
	ref := refPolicy()
	ref.Steps = []StepName{"lint", "unit"}
	outer := note([]StepName{"lint"}, nil)
	original := func(outcome StepOutcome) *RunRecord {
		rec := note([]StepName{"lint", "unit"}, map[StepName]StepOutcome{"lint": StepExecuted, "unit": outcome})
		return &rec
	}
	byName := note([]StepName{"lint", "unit"}, nil)
	without := note([]StepName{"lint"}, nil)
	for name, tc := range map[string]struct {
		original                   *RunRecord
		carried                    []StepName
		missing, skipped, advisory []StepName
	}{
		"passed":                        {original(StepExecuted), []StepName{"unit"}, nil, nil, nil},
		"no outcomes in either":         {&byName, []StepName{"unit"}, nil, nil, nil},
		"skipped":                       {original(StepSkipped), []StepName{"unit"}, []StepName{"unit"}, []StepName{"unit"}, nil},
		"advisory":                      {original(StepAdvisory), []StepName{"unit"}, []StepName{"unit"}, nil, []StepName{"unit"}},
		"the original does not list it": {&without, []StepName{"unit"}, []StepName{"unit"}, nil, nil},
		"in the original, not carried":  {original(StepExecuted), nil, []StepName{"unit"}, nil, nil},
		"no original":                   {nil, []StepName{"unit"}, []StepName{"unit"}, nil, nil},
	} {
		rec := outer
		rec.CarriedOriginal = tc.original
		got := CompareToReference(ref, rec, tc.carried...)
		if !reflect.DeepEqual(got.Missing, tc.missing) || !reflect.DeepEqual(got.ListedButSkipped, tc.skipped) || !reflect.DeepEqual(got.ListedButAdvisory, tc.advisory) {
			t.Errorf("%s: missing %v, skipped %v, advisory %v; want %v, %v, %v", name, got.Missing, got.ListedButSkipped, got.ListedButAdvisory, tc.missing, tc.skipped, tc.advisory)
		}
	}

	// A step the new note ran itself is judged there: the original cannot
	// repair it, nor name it as carried.
	rec := note([]StepName{"lint", "unit"}, map[StepName]StepOutcome{"lint": StepExecuted, "unit": StepSkipped})
	rec.CarriedOriginal = original(StepExecuted)
	if got := CompareToReference(ref, rec, "unit"); !reflect.DeepEqual(got.Missing, []StepName{"unit"}) {
		t.Errorf("the note's own skip was repaired by its original: %+v", got)
	}
}
