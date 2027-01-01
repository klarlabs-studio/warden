package application

import (
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// A push that reuses its pass says as much about the checks it does not run as
// the push that ran the gate, in its result and in the posted status.
func TestLanes_TheStatusAndAReusedPushNameWhatDidNotRunHere(t *testing.T) {
	rig := newReuseRig(t)
	cfg := prePushCfg()
	cfg.Steps["release"] = []domain.StepName{"unit-amd64", "fuzz"}
	cfg.Status = domain.StatusConfig{Enabled: boolPtr(true)}
	rig.r.Configs = fakeConfigs{cfg: cfg}
	forge := &fakeForge{available: true}
	rig.r.Forge = forge
	check := func(push, want string, res RunResult) {
		t.Helper()
		if len(res.Policy.Elsewhere) != 2 {
			t.Errorf("%s: result names %+v", push, res.Policy.Elsewhere)
		}
		// The steps that ran must not read as part of what did not.
		if len(forge.statuses) != 1 || forge.statuses[0].description != want {
			t.Errorf("%s: statuses = %+v", push, forge.statuses)
		}
		forge.statuses = nil
	}
	res, err := rig.r.Run(t.Context(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	check("first push", "warden gate passed; not run here: unit-amd64, fuzz; steps: test, lint", res)
	rig.haveNote = true
	rig.kernel.ran, rig.git.wroteNote, rig.git.notesPushed = nil, false, false
	res, reused := rig.second(t)
	if !reused {
		t.Fatal("the same push must reuse the pass")
	}
	check("reused push", "warden gate passed, reused; not run here: unit-amd64, fuzz; steps as recorded in the note", res)
}

func TestLanes_ReusedStatusKeepsTheTwoListsApart(t *testing.T) {
	elsewhere := domain.ElsewhereStep{Step: "fuzz", When: []string{domain.LaneSchedule}}
	for want, rec := range map[string]*domain.RunRecord{
		"warden gate passed, reused; not run here: fuzz; steps: unit": {StepsRun: []domain.StepName{"unit"},
			StepOutcomes: map[domain.StepName]domain.StepObservation{"unit": {Outcome: domain.StepExecuted}}},
		"warden gate passed, reused; not run here: fuzz": {},
	} {
		if got := reusedStatusDescription(rec, elsewhere); got != want {
			t.Errorf("description = %q, want %q", got, want)
		}
	}
}
