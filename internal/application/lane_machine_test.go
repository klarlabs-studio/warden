package application

import (
	"context"
	"errors"
	"slices"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// machineRun runs the release lane of e2e (declared linux/amd64) and unit in
// containers on a machine of platform host.
func machineRun(t *testing.T, host string, unit domain.StepStatus, engine func(domain.ExecutionConfig) error) (LaneResult, *laneGit) {
	t.Helper()
	cfg := domain.Config{
		Execution: domain.ExecutionConfig{Mode: "container", Image: "img"},
		Commands:  map[string]string{"e2e": "true", "unit": "true"},
		Steps:     map[string][]domain.StepName{"release": {"e2e", "unit"}},
		Platforms: map[string]string{"e2e": "linux/amd64"},
	}
	r, g := laneRunner(t, cfg)
	r.Settings.Host, r.ContainerOf = host, engine
	r.Kernels = &fakeFactory{kernel: &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{"unit": unit}}}
	res, err := r.RunLane(context.Background(), domain.LaneRelease)
	if err != nil {
		t.Fatal(err)
	}
	return res, g
}

// A run writes the record of its own machine and no other's, and each step in
// it says where it ran.
func TestRunLane_WritesOnlyItsOwnMachinesRecord(t *testing.T) {
	for host, unitOn := range map[string]string{"linux/amd64": "linux/amd64", "linux/arm64": "linux/arm64"} {
		_, g := machineRun(t, host, domain.StepFail, nil)
		if !slices.Equal(g.platforms, []string{host}) {
			t.Fatalf("%s wrote %v", host, g.platforms)
		}
		of := g.written[0].StepPlatforms
		if of["e2e"] != "linux/amd64" || of["unit"] != unitOn {
			t.Errorf("%s: steps on %v", host, of)
		}
	}
}

// A step the engine cannot provide here is not run here: it is no result, and
// the others still run.
func TestRunLane_APlatformTheEngineCannotGiveIsNotRunHere(t *testing.T) {
	res, g := machineRun(t, "linux/arm64", domain.StepPass, func(e domain.ExecutionConfig) error {
		if e.Platform == "linux/amd64" {
			return errors.New("no image for linux/amd64")
		}
		return nil
	})
	if len(res.NotHere) != 1 || res.NotHere[0].Step != "e2e" || res.Verdict != domain.LanePassed {
		t.Fatalf("not here %v, verdict %s", res.NotHere, res.Verdict)
	}
	if rec := g.written[0]; !slices.Equal(rec.StepsRun, []domain.StepName{"unit"}) {
		t.Errorf("steps in the record %v", rec.StepsRun)
	}
	if !slices.Contains(res.Warnings, "not run here: e2e: no image for linux/amd64") {
		t.Errorf("warnings %q", res.Warnings)
	}
}
