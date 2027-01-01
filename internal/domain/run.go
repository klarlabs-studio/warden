package domain

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// Outcome classifies how a run ended. Pending is the live state; the rest are
// terminal.
type Outcome string

const (
	OutcomePending  Outcome = "pending"
	OutcomePassed   Outcome = "passed"   // all steps passed (and, for pre-push, pushed)
	OutcomeFailed   Outcome = "failed"   // a step rejected the change
	OutcomeRejected Outcome = "rejected" // an approver declined at the gate
	OutcomeAborted  Outcome = "aborted"  // operational abort (e.g. branch moved)
	// OutcomeNeedsApproval means the gate needed approval and the surface that
	// started the run may not give it: nobody declined, but nobody who could
	// approve was asked. A person has to run the gate where they can answer.
	OutcomeNeedsApproval Outcome = "needs_approval"
)

// RunID is the identity of a run aggregate. It is a value object: non-empty by
// construction so an aggregate can never exist without identity.
type RunID string

// NewRunID validates and constructs a RunID.
func NewRunID(s string) (RunID, error) {
	if s == "" {
		return "", errors.New("run id must not be empty")
	}
	return RunID(s), nil
}

// ErrRunTerminal is returned when a mutating operation is attempted on a run
// that has already reached a terminal outcome.
var ErrRunTerminal = errors.New("run is already terminal")

// Run is the aggregate root for a single gate invocation. It owns the run's
// lifecycle invariants: validation steps fold in while the run is pending; a
// failing step terminates it as Failed; once validation passes the run may
// require approval, then be pushed (Passed), rejected, or aborted. Terminal
// states are final — the aggregate rejects any further transition. The Runner
// (application service) orchestrates I/O around this aggregate; the rules about
// what may follow what live here, not in the orchestrator.
type Run struct {
	id            RunID
	hook          Hook
	policy        ResolvedPolicy
	branch        string
	results       []StepResult
	warnings      []string
	trackedWrites []TrackedWrite
	lateLogs      map[StepName]string
	findings      []Finding
	findingKeys   map[string]bool
	needsApproval bool
	outcome       Outcome
	message       string
	blocker       Blocker
	record        *RunRecord
	timings       *RunTimings
	queued        *time.Duration
}

// NewRun starts a pending run for a resolved policy on a branch.
func NewRun(id RunID, hook Hook, policy ResolvedPolicy, branch string) *Run {
	return &Run{
		id:          id,
		hook:        hook,
		policy:      policy,
		branch:      branch,
		findingKeys: map[string]bool{},
		outcome:     OutcomePending,
	}
}

func (r *Run) ID() RunID              { return r.id }
func (r *Run) Hook() Hook             { return r.hook }
func (r *Run) Policy() ResolvedPolicy { return r.policy }
func (r *Run) Branch() string         { return r.branch }
func (r *Run) Outcome() Outcome       { return r.outcome }
func (r *Run) Message() string        { return r.message }
func (r *Run) Record() *RunRecord     { return r.record }

// Timings reports how long the run's validation took, or nil when it was not
// measured. Metadata only: no transition reads it.
func (r *Run) Timings() *RunTimings { return r.timings }

// RecordTimings attaches the measured timings. It is allowed in any state —
// a failed run is exactly the one whose timings matter most — and it changes
// nothing about the run's outcome.
func (r *Run) RecordTimings(t *RunTimings) { r.timings = t }

// Blocker reports the environmental obstacle that ended the run, or
// BlockerNone when the run was decided by the change itself. Callers use it to
// pick an exit code: an unrun gate is a different fact from a rejected change.
func (r *Run) Blocker() Blocker { return r.blocker }

// Findings returns a defensive copy of the accumulated findings.
func (r *Run) Findings() []Finding {
	out := make([]Finding, len(r.findings))
	copy(out, r.findings)
	return out
}

// IsTerminal reports whether the run has reached a final outcome.
func (r *Run) IsTerminal() bool { return r.outcome != OutcomePending }

// RecordStep folds a validation step's result into the run: it accumulates the
// result and de-duplicates its findings, tracks a needs-approval request, and
// terminates the run as Failed on a StepFail. It errors if the run is already
// terminal, so a caller cannot record past a decision.
func (r *Run) RecordStep(res StepResult) error {
	if r.IsTerminal() {
		return fmt.Errorf("record step %s: %w", res.Step, ErrRunTerminal)
	}
	switch res.Status {
	case StepPass, StepFail, StepNeedsApproval:
	default:
		return fmt.Errorf("invalid step status %q", res.Status)
	}
	r.results = append(r.results, res)
	r.addFindings(res.Findings)
	r.warnFrom(res)

	switch res.Status {
	case StepFail:
		r.outcome = OutcomeFailed
		// A step that never ran must not be reported as one that ran and
		// rejected the change: "step lint failed" reads as "your code is
		// broken" when the truth is that a sibling repo held golangci-lint's
		// lock, or that node_modules is absent. Name the obstacle instead, and
		// keep it machine-readable on the run so the exit code can follow.
		r.blocker = res.Blocker
		if reason := res.Blocker.Reason(); reason != "" {
			r.message = fmt.Sprintf("step %s could not run: %s", res.Step, reason)
		} else if failed := res.FailedWorkspaces(); len(failed) > 0 {
			// A per-workspace step names where it failed: "step test failed"
			// in a repo of forty packages leaves the reader to find out which.
			r.message = fmt.Sprintf("step %s failed in workspace %s", res.Step, strings.Join(failed, ", "))
		} else {
			r.message = fmt.Sprintf("step %s failed", res.Step)
		}
		// How it ended (#531): a killed container must not read as a
		// failing test.
		if end := res.EndDescription(); end != "" && res.Blocker.Reason() == "" {
			r.message += " (" + end + ")"
		}
	case StepNeedsApproval:
		r.needsApproval = true
	}
	return nil
}

// RequiresApproval reports whether the push gate needs a human decision: a rule
// demanded approval, a step asked for it, or a blocking (high-severity) finding
// exists. This is the domain rule for the gate — not the orchestrator's.
func (r *Run) RequiresApproval() bool {
	if r.policy.RequireApproval || r.needsApproval {
		return true
	}
	for _, f := range r.findings {
		if f.Severity == SeverityHigh {
			return true
		}
	}
	return false
}

// Pass marks a pending run as Passed with no push (the pre-commit terminal).
func (r *Run) Pass() error {
	if err := r.ensurePending(); err != nil {
		return err
	}
	r.outcome = OutcomePassed
	return nil
}

// MarkPushed marks a pending run Passed and attaches its provenance record (the
// pre-push terminal after a successful push).
func (r *Run) MarkPushed(rec RunRecord, message string) error {
	if err := r.ensurePending(); err != nil {
		return err
	}
	r.outcome = OutcomePassed
	r.record = &rec
	r.message = message
	return nil
}

// Reject marks a pending run declined at the approval gate.
func (r *Run) Reject(reason string) error {
	if err := r.ensurePending(); err != nil {
		return err
	}
	r.outcome = OutcomeRejected
	r.message = reason
	return nil
}

// AwaitHuman marks a pending run that reached the approval gate on a surface
// that may not satisfy it. It is terminal, like Reject, and records no push and
// no note; it differs in what it claims: nobody declined the change.
func (r *Run) AwaitHuman(reason string) error {
	if err := r.ensurePending(); err != nil {
		return err
	}
	r.outcome = OutcomeNeedsApproval
	r.message = reason
	return nil
}

// Abort marks a pending run as an operational abort (e.g. the branch moved).
func (r *Run) Abort(reason string) error {
	if err := r.ensurePending(); err != nil {
		return err
	}
	r.outcome = OutcomeAborted
	r.message = reason
	return nil
}

func (r *Run) ensurePending() error {
	if r.IsTerminal() {
		return ErrRunTerminal
	}
	return nil
}

func (r *Run) addFindings(fs []Finding) {
	for _, f := range fs {
		key := fmt.Sprintf("%s:%d:%s", f.File, f.Line, f.Message)
		if r.findingKeys[key] {
			continue
		}
		r.findingKeys[key] = true
		r.findings = append(r.findings, f)
	}
}

// ExecutionEnvironments reports only environments observed by executed steps.
func (r *Run) ExecutionEnvironments() map[StepName]ExecutionEnvironment {
	var out map[StepName]ExecutionEnvironment
	for i := range r.results {
		res := &r.results[i]
		if res.Environment != nil && res.Reuse == nil {
			if out == nil {
				out = make(map[StepName]ExecutionEnvironment)
			}
			out[res.Step] = *res.Environment
		}
	}
	return out
}

// StepPlatforms is the platform of each step that has a declared one.
func (r *Run) StepPlatforms() map[StepName]string {
	var out map[StepName]string
	for i := range r.results {
		if res := &r.results[i]; res.Platform != "" {
			if out == nil {
				out = make(map[StepName]string)
			}
			out[res.Step] = res.Platform
		}
	}
	return out
}

// ExecutionContracts includes only actual, passing command observations.
func (r *Run) ExecutionContracts() map[StepName]ExecutionContract {
	var out map[StepName]ExecutionContract
	for i := range r.results {
		res := &r.results[i]
		if res.Status == StepPass && res.Contract != nil && res.Reuse == nil {
			if out == nil {
				out = make(map[StepName]ExecutionContract)
			}
			contractCopy := *res.Contract
			contractCopy.Inputs = maps.Clone(res.Contract.Inputs)
			out[res.Step] = contractCopy
		}
	}
	return out
}

// ExecutionReuses makes cached local evidence visible to delivery surfaces.
func (r *Run) ExecutionReuses() map[StepName]ExecutionReuse {
	var out map[StepName]ExecutionReuse
	for i := range r.results {
		res := &r.results[i]
		if res.Reuse != nil {
			if out == nil {
				out = make(map[StepName]ExecutionReuse)
			}
			out[res.Step] = *res.Reuse
		}
	}
	return out
}

// StepOutcomes reports what was observed of every step folded into the run,
// for the signed record of a profiled run. Unlike StepNotes it lists executed
// steps too, and keeps a prediction apart from a host cache hit. A step that
// never reached the run (the push gate, a step after a failure) is absent:
// nothing was observed of it.
func (r *Run) StepOutcomes() map[StepName]StepObservation {
	var out map[StepName]StepObservation
	for i := range r.results {
		res := &r.results[i]
		if out == nil {
			out = make(map[StepName]StepObservation)
		}
		obs := StepObservation{Outcome: res.ObservedOutcome()}
		if obs.Outcome == StepExecuted {
			obs.Agent = res.Agent
			// Only an agent that ran now has a boundary to report; a cached or
			// skipped agent step ran nothing.
			if res.Agent != "" {
				obs.observeAgentBoundary(res.AgentBoundary)
			}
		}
		out[res.Step] = obs
	}
	return out
}

// StepNotes reports the steps that passed through the run WITHOUT executing —
// cached or skipped — with why. A step absent from the map executed. Delivery
// surfaces use it so a skipped review is never presented as a review that ran;
// it is deliberately not part of the signed record (see StepResult.Outcome).
func (r *Run) StepNotes() map[StepName]OutcomeNote {
	var out map[StepName]OutcomeNote
	for i := range r.results {
		if n, ok := r.results[i].Note(); ok {
			if out == nil {
				out = make(map[StepName]OutcomeNote)
			}
			out[r.results[i].Step] = n
		}
	}
	return out
}

// StepLabels reports the clause each step's name carries on the text
// surfaces (StepResult.Label): StepNotes' steps, plus agent steps that ran.
func (r *Run) StepLabels() map[StepName]string {
	var out map[StepName]string
	for i := range r.results {
		if l, ok := r.results[i].Label(); ok {
			if out == nil {
				out = make(map[StepName]string)
			}
			out[r.results[i].Step] = l
		}
	}
	return out
}

// warnFrom says, as a run warning, what a hook manager printed about its hooks
// (#566), that a step passed only after it had failed (#597), and that a failed
// step's output could not be kept (#531).
func (r *Run) warnFrom(res StepResult) {
	if res.HookReport != "" {
		r.Warn(res.HookReport)
	}
	if n := len(res.FailedAttempts); n > 0 && res.Status == StepPass {
		r.Warn(fmt.Sprintf("%s passed on attempt %d; warden repeated it because it failed before (%s)",
			res.Step, n+1, strings.Join(res.FailedAttempts, "; ")))
	}
	if res.LogError != "" {
		r.Warn("could not keep " + string(res.Step) + "'s full output: " + res.LogError)
	}
}

// NoteLateResult takes what a step that failed after the run had already
// failed, in the same parallel batch, still has to say: its log, or why it
// has none (#531).
func (r *Run) NoteLateResult(res StepResult) {
	if res.LogPath != "" {
		r.NoteFailureLog(res.Step, res.LogPath)
	}
	r.warnFrom(res)
}

// NoteFailureLog records the log of a step that failed after the run had
// already failed, in the same parallel batch, so its path is named too (#531).
func (r *Run) NoteFailureLog(step StepName, path string) {
	if r.lateLogs == nil {
		r.lateLogs = map[StepName]string{}
	}
	r.lateLogs[step] = path
}

// FailureLogs reports, per failed step, the local file holding its complete
// output (#531).
func (r *Run) FailureLogs() map[StepName]string {
	var out map[StepName]string
	add := func(step StepName, path string) {
		if out == nil {
			out = make(map[StepName]string)
		}
		out[step] = path
	}
	for i := range r.results {
		if r.results[i].LogPath != "" {
			add(r.results[i].Step, r.results[i].LogPath)
		}
	}
	for step, path := range r.lateLogs {
		add(step, path)
	}
	return out
}

// TrackedWrite is a parallel batch whose shared steps changed tracked files.
type TrackedWrite struct {
	Batch []StepName
	Paths []string
}

// NoteTrackedWrite records that steps sharing the worktree in a parallel
// batch changed tracked files (#535), so the push's refusal to attest a dirty
// tree can name the ones still dirty.
func (r *Run) NoteTrackedWrite(w TrackedWrite) { r.trackedWrites = append(r.trackedWrites, w) }

// TrackedWrites reports the batches recorded with NoteTrackedWrite.
func (r *Run) TrackedWrites() []TrackedWrite { return slices.Clone(r.trackedWrites) }

// RecordQueued records how long the run waited for its gate prefix before
// its steps started (#542). It is not part of validation.
func (r *Run) RecordQueued(d time.Duration) {
	if d < 0 {
		d = 0
	}
	r.queued = &d
}

// Queued reports the wait recorded with RecordQueued; ok is false when the run
// had no prefix to wait for.
func (r *Run) Queued() (d time.Duration, ok bool) {
	if r.queued == nil {
		return 0, false
	}
	return *r.queued, true
}

// Warn records a notice the developer must see whatever the outcome.
func (r *Run) Warn(msg string) { r.warnings = append(r.warnings, msg) }

// Warnings reports the notices recorded with Warn, in order.
func (r *Run) Warnings() []string { return slices.Clone(r.warnings) }

// Advisories reports each advisory step's summary (ADR 0017), for local
// output only.
func (r *Run) Advisories() map[StepName]string {
	var out map[StepName]string
	for i := range r.results {
		if r.results[i].Outcome != StepAdvisory {
			continue
		}
		if out == nil {
			out = make(map[StepName]string)
		}
		report := r.results[i].Summary
		if r.results[i].Output != "" {
			report += "\n" + r.results[i].Output
		}
		out[r.results[i].Step] = report
	}
	return out
}

// StepDeadlines reports, in milliseconds, the deadline warden applied to each
// step that executed in this run. A cached, predicted or skipped step ran
// nothing, so no deadline can be evidence about it.
func (r *Run) StepDeadlines() map[StepName]int64 {
	var out map[StepName]int64
	for i := range r.results {
		res := &r.results[i]
		if res.Deadline <= 0 || res.Reuse != nil || res.ObservedOutcome() != StepExecuted {
			continue
		}
		if out == nil {
			out = make(map[StepName]int64)
		}
		out[res.Step] = res.Deadline.Milliseconds()
	}
	return out
}

// ExecutionObservations reports fresh container probes only. Values are copied
// so pointer fields cannot mutate the record after capture.
func (r *Run) ExecutionObservations() map[StepName]ContainerObservation {
	var out map[StepName]ContainerObservation
	for i := range r.results {
		res := &r.results[i]
		if res.Observed == nil || res.Environment == nil || res.Reuse != nil || res.ObservedOutcome() != StepExecuted || len(res.Workspaces) != 0 {
			continue
		}
		if out == nil {
			out = make(map[StepName]ContainerObservation)
		}
		out[res.Step] = res.Observed.Clone()
	}
	return out
}
