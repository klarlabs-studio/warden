package steps

import (
	"context"
	"testing"
	"time"
)

// budgetContext gives a step the budget d the way the executor does: Budget
// first, and the step's deadline derived from it, never before it. Building
// the context first and Budget after it (with a slow t.TempDir between) puts
// Budget after the deadline, so a step the deadline stopped ends before its
// own Budget and reads as not stopped by it: a test artifact, which the
// executor's order rules out (see kernel's
// TestExecutorTheStepsDeadlineIsNeverBeforeItsBudget).
func budgetContext(t *testing.T, d time.Duration) (context.Context, time.Time) {
	t.Helper()
	budget := time.Now().Add(d)
	ctx, cancel := context.WithDeadline(context.Background(), budget)
	t.Cleanup(cancel)
	return ctx, budget
}
