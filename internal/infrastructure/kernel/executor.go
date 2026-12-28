// Package kernel wires Warden's pipeline onto the axi-go execution kernel:
// each step becomes an axi Action bound to an ActionExecutor, effect profiles
// gate the terminal push on approval, and evidence records flow back for the
// run-level tamper-evident chain (§4.4).
package kernel

import (
	"context"
	"fmt"
	"sync"
	"time"

	axidomain "go.klarlabs.de/axi/domain"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// resultKey is the ExecutionResult.Data key under which a step's normalized
// StepResult is carried back to the runner. A step never fails the axi session
// on a policy rejection — it reports pass/fail in the result so its evidence is
// always recorded; only operational errors abort the session.
const resultKey = "step_result"

// stepExecutor adapts an application.Step to axi-go's ActionExecutor. It is
// built per run and closes over the StepContext resolved for that run, so
// per-step agent/budget/command selection is baked in at registration.
type stepExecutor struct {
	step application.Step
	sc   application.StepContext
	// priors is a pointer to the run's accumulating findings so each step sees
	// what earlier steps reported (wire protocol's prior_findings). priorsMu
	// guards it: steps in a parallel batch share this pointer, so both the read
	// (snapshot into the step context) and the append run under the lock. Batched
	// steps are independent by construction, so which siblings' findings a step
	// happens to observe is immaterial — the lock only keeps the slice race-free.
	priors   *[]domain.Finding
	priorsMu *sync.Mutex
}

// Execute runs the wrapped step and converts its outcome into an axi
// ExecutionResult plus evidence records. A non-nil error is reserved for
// operational failures (the step could not run); a policy rejection is carried
// as StepFail inside the result so the runner, not the kernel, owns the
// abort decision and the evidence is still recorded.
func (e stepExecutor) Execute(ctx context.Context, _ any, _ axidomain.CapabilityInvoker) (axidomain.ExecutionResult, []axidomain.EvidenceRecord, error) {
	sc := e.sc
	// Per-step worktree isolation: when the runner assigned this step its own
	// ephemeral worktree (a parallel-batch step), run against it instead of the
	// shared canonical worktree so its writes can't race a sibling's.
	if sc.WorktreeFor != nil {
		if dir := sc.WorktreeFor(e.step.Name()); dir != "" {
			sc.WorktreeDir = dir
		}
	}
	if e.priors != nil {
		e.priorsMu.Lock()
		sc.PriorFindings = append([]domain.Finding(nil), *e.priors...)
		e.priorsMu.Unlock()
	}

	// A per-step timeout cancels the step's context so a wedged command/agent
	// can't hang the whole gate.
	// The step learns when its own budget runs out, and whether a deadline of
	// the caller's ends first, so it can tell its own kill from anything else
	// at the moment its command ends (ADR 0019).
	if sc.Timeout > 0 {
		sc.Budget = time.Now().Add(sc.Timeout)
		if pd, ok := ctx.Deadline(); ok && !pd.After(sc.Budget) {
			sc.BudgetCutByCaller = true
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, sc.Timeout)
		defer cancel()
	}

	res, err := e.step.Run(ctx, sc)
	if err != nil {
		return axidomain.ExecutionResult{}, nil, fmt.Errorf("step %s: %w", e.step.Name(), err)
	}
	// Recorded here, where the deadline is applied, so it is what warden
	// enforced rather than what a config asked for.
	if sc.Timeout > 0 {
		res.Deadline = sc.Timeout
	}
	if e.priors != nil {
		e.priorsMu.Lock()
		*e.priors = append(*e.priors, res.Findings...)
		e.priorsMu.Unlock()
	}

	return axidomain.ExecutionResult{
			Data:    map[string]any{resultKey: res},
			Summary: res.Summary,
		},
		evidenceFor(res),
		nil
}

// evidenceFor turns a step result into evidence records: one summary record
// for the step outcome plus one per finding, so the run-level chain captures
// exactly what each step observed.
//
// An advisory step's record says advisory, never pass (ADR 0017); it carries
// no findings, because the note is public.
func evidenceFor(res domain.StepResult) []axidomain.EvidenceRecord {
	status := string(res.Status)
	if res.Outcome == domain.StepAdvisory {
		status = string(domain.StepAdvisory)
	}
	records := []axidomain.EvidenceRecord{{
		Kind:   fmt.Sprintf("%s.%s", res.Step, status),
		Source: string(res.Step),
		Value: map[string]any{
			"status": status,
			"fixed":  res.Fixed,
		},
	}}
	// A repeated step's earlier failures, so the note of a pass shows them (#597).
	for _, end := range res.FailedAttempts {
		records = append(records, axidomain.EvidenceRecord{Kind: fmt.Sprintf("%s.failed-attempt", res.Step), Source: string(res.Step), Value: map[string]any{"ended": end}})
	}
	if res.Environment != nil && res.Reuse == nil {
		records = append(records, axidomain.EvidenceRecord{Kind: fmt.Sprintf("%s.environment", res.Step), Source: string(res.Step), Value: *res.Environment})
	}
	if res.Observed != nil && res.Environment != nil && res.Reuse == nil && res.ObservedOutcome() == domain.StepExecuted && len(res.Workspaces) == 0 {
		records = append(records, axidomain.EvidenceRecord{Kind: fmt.Sprintf("%s.observation", res.Step), Source: string(res.Step), Value: res.Observed.Clone()})
	}
	if res.Reuse != nil {
		records = append(records, axidomain.EvidenceRecord{Kind: fmt.Sprintf("%s.reuse", res.Step), Source: string(res.Step), Value: *res.Reuse})
	}
	if res.Contract != nil && res.Reuse == nil {
		records = append(records, axidomain.EvidenceRecord{Kind: fmt.Sprintf("%s.contract", res.Step), Source: string(res.Step), Value: *res.Contract})
	}
	// A per-workspace step records what ran where: one record per workspace,
	// in the step's (path) order, so the chain says which workspaces a passing
	// step covered rather than only that it passed.
	for _, w := range res.Workspaces {
		value := map[string]any{"workspace": w.Workspace, "status": string(w.Status)}
		if w.Mode == domain.WorkspaceModeBatch {
			// One command ran for all of them: the status is the batch's.
			value["mode"] = w.Mode
		}
		records = append(records, axidomain.EvidenceRecord{Kind: fmt.Sprintf("%s.workspace", res.Step), Source: string(res.Step), Value: value})
	}
	for _, f := range res.Findings {
		records = append(records, axidomain.EvidenceRecord{
			Kind:   fmt.Sprintf("%s.finding", res.Step),
			Source: string(res.Step),
			Value: map[string]any{
				"severity": string(f.Severity),
				"message":  f.Message,
				"file":     f.File,
				"line":     f.Line,
			},
		})
	}
	return records
}

// stepResultFrom extracts the StepResult a stepExecutor stashed in an axi
// result. It returns ok=false when the data shape is unexpected.
func stepResultFrom(result *axidomain.ExecutionResult) (domain.StepResult, bool) {
	if result == nil {
		return domain.StepResult{}, false
	}
	data, ok := result.Data.(map[string]any)
	if !ok {
		return domain.StepResult{}, false
	}
	sr, ok := data[resultKey].(domain.StepResult)
	return sr, ok
}
