package kernel

import (
	"context"
	"errors"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// seeingStep notes the container platform it was given.
type seeingStep struct{ saw *string }

func (seeingStep) Name() domain.StepName { return "unit" }

func (s seeingStep) Run(_ context.Context, sc application.StepContext) (domain.StepResult, error) {
	*s.saw = sc.Container.Environment.Platform
	return domain.StepResult{Step: "unit", Status: domain.StepPass}, nil
}

// runUnit runs the step "unit", declared for want, on an engine whose own
// platform is linux/arm64.
func runUnit(t *testing.T, want string, refuse map[string]error) (saw string, res domain.StepResult) {
	t.Helper()
	before := resolveContainer
	t.Cleanup(func() { resolveContainer = before })
	resolveContainer = func(cfg domain.ExecutionConfig) (*application.ContainerExecution, error) {
		if err := refuse[cfg.Platform]; err != nil {
			return nil, err
		}
		platform := cfg.Platform
		if platform == "" {
			platform = "linux/arm64"
		}
		return &application.ContainerExecution{Environment: domain.ExecutionEnvironment{Platform: platform}}, nil
	}
	policy := domain.ResolvedPolicy{
		Hook: domain.PrePush, Steps: []domain.StepName{"unit"},
		Execution: domain.ExecutionConfig{Mode: "container", Image: "img"},
		Commands:  map[string]string{"unit": "true"},
		Platforms: map[domain.StepName]string{"unit": want},
	}
	priors := []domain.Finding{}
	k, err := NewFactory(application.Registry{"unit": seeingStep{&saw}}).New(policy, application.StepContext{}, &priors, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := k.Execute(context.Background(), "unit")
	if err != nil {
		t.Fatal(err)
	}
	return saw, out.Result
}

// platforms: chooses the container platform of its step, and what ran is
// recorded.
func TestBuild_AStepGetsAContainerOfItsPlatform(t *testing.T) {
	saw, res := runUnit(t, "linux/amd64", nil)
	if saw != "linux/amd64" || res.Platform != "linux/amd64" || res.Status != domain.StepPass {
		t.Errorf("saw %q, result %+v", saw, res)
	}
}

// An engine that cannot give the platform stops the step, with the reason.
func TestBuild_APlatformTheEngineCannotGiveStopsTheStep(t *testing.T) {
	saw, res := runUnit(t, "linux/amd64", map[string]error{"linux/amd64": errors.New("no image for linux/amd64")})
	if saw != "" || res.Status != domain.StepFail || res.Blocker != domain.BlockerPlatform || !strings.Contains(res.Summary, "no image for linux/amd64") {
		t.Errorf("saw %q, result %+v", saw, res)
	}
}
