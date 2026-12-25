package kernel

import (
	"context"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// The executor is what applies a step's deadline, so it is the one place that
// can record the deadline as observed rather than as configured.
func TestExecutorRecordsTheDeadlineItApplied(t *testing.T) {
	for _, timeout := range []time.Duration{0, 5 * time.Minute} {
		lint := &fakeStep{name: domain.StepLint, status: domain.StepPass}
		policy := policyFor(domain.StepLint)
		if timeout > 0 {
			policy.Timeouts = map[domain.StepName]time.Duration{domain.StepLint: timeout}
		}
		k, err := newFactory(lint).New(policy, application.StepContext{}, new([]domain.Finding), nil)
		if err != nil {
			t.Fatal(err)
		}
		out, err := k.Execute(context.Background(), domain.StepLint)
		if err != nil {
			t.Fatal(err)
		}
		if out.Result.Deadline != timeout {
			t.Errorf("timeout %s: recorded deadline %s", timeout, out.Result.Deadline)
		}
	}
}

// ADR 0019: the executor, which applies the deadline, tells the step when its
// own budget runs out, and whether a deadline of the caller's ends first. The
// step decides from that at the moment its command ends.
func TestExecutorGivesTheStepItsBudget(t *testing.T) {
	for name, tc := range map[string]struct {
		timeout, parent time.Duration
		wantBudget, cut bool
	}{
		"no timeout":                          {0, 0, false, false},
		"its own budget":                      {5 * time.Minute, 0, true, false},
		"a later deadline of the caller's":    {100 * time.Millisecond, 5 * time.Minute, true, false},
		"an earlier deadline of the caller's": {5 * time.Minute, 100 * time.Millisecond, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			step := &fakeStep{name: domain.StepLint, status: domain.StepPass}
			policy := policyFor(domain.StepLint)
			if tc.timeout > 0 {
				policy.Timeouts = map[domain.StepName]time.Duration{domain.StepLint: tc.timeout}
			}
			k, err := newFactory(step).New(policy, application.StepContext{}, new([]domain.Finding), nil)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			if tc.parent > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.parent)
				defer cancel()
			}
			before := time.Now()
			if _, err := k.Execute(ctx, domain.StepLint); err != nil {
				t.Fatal(err)
			}
			got := step.sc
			if got.Budget.IsZero() == tc.wantBudget {
				t.Fatalf("budget %v, want set=%v", got.Budget, tc.wantBudget)
			}
			if tc.wantBudget && (got.Budget.Before(before.Add(tc.timeout)) || got.Budget.After(time.Now().Add(tc.timeout))) {
				t.Errorf("budget %v is not the step's own timeout from its start", got.Budget)
			}
			if got.BudgetCutByCaller != tc.cut {
				t.Errorf("cut by caller = %v, want %v", got.BudgetCutByCaller, tc.cut)
			}
		})
	}
}

// ADR 0019: a step reads timed_out when it stopped trying at or after its
// Budget (StepContext.StoppedByBudget). That holds for a step the deadline
// stopped only if the deadline is never before Budget, so the executor sets
// Budget first and derives the deadline after it; Go timers never fire
// early, so when the context ends the clock is past Budget. Building them the
// other way round is what made a test read a stopped step as not stopped.
func TestExecutorTheStepsDeadlineIsNeverBeforeItsBudget(t *testing.T) {
	for range 50 {
		step := &fakeStep{name: domain.StepLint, status: domain.StepPass}
		policy := policyFor(domain.StepLint)
		policy.Timeouts = map[domain.StepName]time.Duration{domain.StepLint: time.Minute}
		k, err := newFactory(step).New(policy, application.StepContext{}, new([]domain.Finding), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := k.Execute(context.Background(), domain.StepLint); err != nil {
			t.Fatal(err)
		}
		if step.deadline.IsZero() || step.deadline.Before(step.sc.Budget) {
			t.Fatalf("the step's deadline %v is before its Budget %v", step.deadline, step.sc.Budget)
		}
	}
}
