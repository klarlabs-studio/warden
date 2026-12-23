package steps

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

type scriptedStep struct {
	res domain.StepResult
	err error
}

func (s scriptedStep) Name() domain.StepName { return domain.StepReview }
func (s scriptedStep) Run(context.Context, application.StepContext) (domain.StepResult, error) {
	return s.res, s.err
}

func TestAdvisoryStep(t *testing.T) {
	failing := domain.StepResult{
		Step: domain.StepReview, Status: domain.StepFail, Blocker: domain.BlockerEnvironment,
		Summary:  "review could not run (missing toolchain)",
		Findings: []domain.Finding{{Severity: domain.SeverityHigh, Message: "a.go:3 unchecked error"}},
	}
	exited := domain.StepResult{
		Step: domain.StepReview, Status: domain.StepFail, Summary: "review failed", ExitCode: 1,
		Findings: []domain.Finding{{Severity: domain.SeverityHigh, Message: "unchecked error"}},
	}
	timedOut := domain.StepResult{
		Step: domain.StepReview, Status: domain.StepFail, Summary: "review timed out",
		Findings: []domain.Finding{{Severity: domain.SeverityHigh, Message: "review timed out after 1s", Rule: "step/timeout"}},
	}
	passing := domain.StepResult{
		Step: domain.StepReview, Status: domain.StepPass, Summary: "review passed",
		Contract: &domain.ExecutionContract{}, PredictionSavedAt: time.Now(),
		Output: "low b.go:7 a smaller finding\n",
	}
	predicted := domain.StepResult{
		Step: domain.StepReview, Status: domain.StepPass, Summary: "review (cached)",
		Reuse: &domain.ExecutionReuse{Source: domain.PredictionPurpose},
	}
	cached := domain.StepResult{Step: domain.StepReview, Status: domain.StepPass, Outcome: domain.StepCached}
	for _, tc := range []struct {
		name        string
		inner       domain.StepResult
		summaryHas  []string
		summaryLack string
	}{
		{"a missing program is shown and passes the gate", failing, []string{"review: did not run (missing toolchain), advisory", "a.go:3 unchecked error"}, "passed"},
		{"a failing exit is shown with its status", exited, []string{"review: exit 1, advisory", "unchecked error"}, "passed"},
		{"a time-out", timedOut, []string{"review: timed out, advisory"}, "passed"},
		{"exit 0 is not reported as passed, and its output is shown", passing, []string{"review: exit 0, advisory", "low b.go:7 a smaller finding"}, "passed"},
		{"a staged prediction did not run now", predicted, []string{"review: exit 0 on an earlier run (cached, not run now), advisory"}, "passed"},
		{"nor did a cache hit", cached, []string{"review: exit 0 on an earlier run (cached, not run now), advisory"}, "passed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NewAdvisoryStep(scriptedStep{res: tc.inner}).Run(context.Background(), application.StepContext{})
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != domain.StepPass || got.Outcome != domain.StepAdvisory || got.Blocker != domain.BlockerNone {
				t.Errorf("got %s/%s/%s, want pass/advisory/no blocker", got.Status, got.Outcome, got.Blocker)
			}
			// Findings reach the public note and the PR comment; a contract or
			// a reuse would let the step count as a required step that ran.
			if len(got.Findings) != 0 || got.Contract != nil || got.Reuse != nil || !got.PredictionSavedAt.IsZero() {
				t.Errorf("result keeps findings, a contract, a reuse or a prediction: %+v", got)
			}
			if got.ObservedOutcome() != domain.StepAdvisory {
				t.Errorf("observed outcome %s, want advisory", got.ObservedOutcome())
			}
			if n, ok := got.Note(); !ok || n.String() != "advisory" {
				t.Errorf("note %q (%v), want exactly \"advisory\": no output or counts in public", n.String(), ok)
			}
			for _, s := range tc.summaryHas {
				if !strings.Contains(got.Summary, s) {
					t.Errorf("summary %q lacks %q", got.Summary, s)
				}
			}
			if strings.Contains(got.Summary, tc.summaryLack) {
				t.Errorf("summary %q says %q", got.Summary, tc.summaryLack)
			}
		})
	}
	t.Run("warden failing to run the step stays an error", func(t *testing.T) {
		boom := errors.New("no worktree")
		if _, err := NewAdvisoryStep(scriptedStep{err: boom}).Run(context.Background(), application.StepContext{}); !errors.Is(err, boom) {
			t.Errorf("err = %v, want %v", err, boom)
		}
	})
}

// A long output keeps its start and its end, where tools print their
// verdict, cuts on rune boundaries and says how much it left out.
func TestKeepEnds(t *testing.T) {
	if got := keepEnds("short", 100); got != "short" {
		t.Errorf("short output changed: %q", got)
	}
	long := "START" + strings.Repeat("ü", 5000) + "VERDICT: block"
	got := keepEnds(long, 400)
	if !strings.HasPrefix(got, "START") || !strings.HasSuffix(got, "VERDICT: block") {
		t.Errorf("ends not kept: %q…%q", got[:10], got[len(got)-20:])
	}
	if !utf8.ValidString(got) {
		t.Error("cut inside a rune")
	}
	var left int
	if _, err := fmt.Sscanf(got[strings.Index(got, "… ")+len("… "):], "%d bytes left out", &left); err != nil {
		t.Fatalf("no left-out count: %q", got)
	}
	marker := fmt.Sprintf("\n… %d bytes left out …\n", left)
	if len(got)-len(marker)+left != len(long) {
		t.Errorf("left-out count %d does not add up: kept %d of %d", left, len(got)-len(marker), len(long))
	}
	if len(got)-len(marker) > 400 {
		t.Errorf("kept %d bytes, limit 400", len(got)-len(marker))
	}
}
