package steps

import (
	"context"
	"fmt"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// PlatformStep runs a step whose result counts on one platform only.
type PlatformStep struct {
	inner      application.Step
	want, have string
	// refused is why the engine could not give a container of want.
	refused error
}

// NewPlatformStep wraps inner: want is the declared platform, have the one
// inner would run on.
func NewPlatformStep(inner application.Step, want, have string) PlatformStep {
	return PlatformStep{inner: inner, want: want, have: have}
}

// NewUnavailablePlatformStep is inner where the engine cannot give the
// declared platform: it is not run and stops the gate, with why.
func NewUnavailablePlatformStep(inner application.Step, want string, why error) PlatformStep {
	return PlatformStep{inner: inner, want: want, refused: why}
}

func (s PlatformStep) Name() domain.StepName { return s.inner.Name() }

// Run runs the step where its result can count and records the platform.
// Anywhere else it is not run and stops the gate: a pass without it would read
// as its pass, and a run of it would prove nothing.
func (s PlatformStep) Run(ctx context.Context, sc application.StepContext) (domain.StepResult, error) {
	if s.have != s.want {
		message := fmt.Sprintf("%s counts only on %s; here it would run on %s, so it was not run. "+
			"Run the gate on %s, or move the step to steps.schedule or steps.release",
			s.Name(), s.want, s.have, s.want)
		if s.refused != nil {
			message = fmt.Sprintf("%s counts only on %s, and no container of it can be had, so it was not run: %v", s.Name(), s.want, s.refused)
		}
		return domain.StepResult{
			Step:     s.Name(),
			Status:   domain.StepFail,
			Blocker:  domain.BlockerPlatform,
			Summary:  message,
			Findings: []domain.Finding{{Severity: domain.SeverityHigh, Message: message, Rule: "step/platform"}},
		}, nil
	}
	res, err := s.inner.Run(ctx, sc)
	res.Platform = s.have
	return res, err
}
