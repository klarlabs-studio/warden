package domain

import (
	"fmt"
	"time"
)

// Severity classifies a finding.
type Severity string

const (
	SeverityInfo   Severity = "info"
	SeverityLow    Severity = "low"
	SeverityMedium Severity = "medium"
	SeverityHigh   Severity = "high"
)

// Finding is a single issue reported by a step. Mirrors the custom-step wire
// schema (§6) so built-in and subprocess steps produce the same shape.
//
// The fields below Line are the REMEDIATION half, and they exist because a
// finding that only describes a problem leaves its reader to rediscover the
// answer the step already had. A human reads "line too long" and goes looking
// for the formatter; an agent reads it, guesses, and re-runs the whole gate to
// learn whether the guess was right. The step usually knows which rule fired,
// what breaks if it is ignored, and the command that resolves it — so say all
// three rather than making every reader derive them again.
//
// All of them are optional. A step reporting only severity and message stays as
// valid as it was, which is what keeps existing subprocess steps working.
type Finding struct {
	Severity Severity `json:"severity"`
	Message  string   `json:"message"`
	File     string   `json:"file,omitempty"`
	Line     int      `json:"line,omitempty"`
	// Rule is the identifier the tool fired, e.g. "SA4006" or "no-unused-vars".
	// It is what a reader searches for, waives, or baselines — none of which
	// prose supports.
	Rule string `json:"rule,omitempty"`
	// Why explains what breaks if this is ignored. Severity RANKS a finding;
	// only this justifies it, and an unjustified finding is the kind people
	// learn to scroll past.
	Why string `json:"why,omitempty"`
	// Fix carries the remediation, when the step knows one.
	Fix *Fix `json:"fix,omitempty"`
	// FromSARIF marks a finding read from a SARIF file the step's command
	// wrote (Config.Diagnostics), rather than one the step reported itself.
	// It only lets delivery surfaces (the feedback document's source) say
	// where the finding came from; it is not serialized and is not part of
	// the evidence chain.
	FromSARIF bool `json:"-"`
}

// Fix is a remediation a step offers for a finding: a command to run, a patch to
// apply, or neither.
//
// Both forms are ADVISORY. Warden never applies a Fix on the strength of the
// finding alone — folding changes back into the tree is a policy decision
// expressed by an `auto_fix` budget, and a step must not be able to escalate
// itself into a tree write just by attaching a patch. What this does is close
// the loop for the reader: an agent can apply it and re-run, a human can paste
// it.
type Fix struct {
	// Command is a shell command that resolves the finding, e.g.
	// "gofmt -w internal/foo.go". It should be runnable from the repo root and
	// should fix only what the finding describes.
	Command string `json:"command,omitempty"`
	// Patch is a unified diff resolving the finding. Preferred over Command when
	// the change is known exactly, because it can be reviewed before it is
	// applied rather than only after.
	Patch string `json:"patch,omitempty"`
}

// Actionable reports whether a finding carries a remediation its reader can act
// on, as opposed to only a description of the problem.
func (f Finding) Actionable() bool {
	return f.Fix != nil && (f.Fix.Command != "" || f.Fix.Patch != "")
}

// StepStatus is the outcome a step reports.
type StepStatus string

const (
	StepPass          StepStatus = "pass"
	StepFail          StepStatus = "fail"
	StepNeedsApproval StepStatus = "needs_approval"
)

// Blocker classifies a step failure whose cause is the MACHINE rather than the
// change under gate. A step that never ran has not judged the tree, and saying
// "step lint failed" about it sends the developer hunting a lint error that does
// not exist. The gate still fails — "I could not check" is not "the tree is
// clean" — but the verdict must name the real obstacle, and automation must be
// able to tell the two apart without parsing prose.
type Blocker string

const (
	// BlockerNone is the ordinary case: the step ran and rejected the change.
	BlockerNone Blocker = ""
	// BlockerContention means the tool refused to start because another process
	// holds its machine-global lock (golangci-lint). Nothing is wrong
	// with the tree and nothing needs fixing: retrying later is the remedy.
	BlockerContention Blocker = "contention"
	// BlockerEnvironment means the command's toolchain or dependencies are not
	// installed in the checkout (`sh: astro: command not found`). Retrying
	// changes nothing; a human must run the remediation first.
	BlockerEnvironment Blocker = "environment"
	// BlockerConfig means the repository's own configuration cannot satisfy
	// what its compliance profile requires of the step: an agent step the
	// profile requires to run has no agent or command to run it. Retrying
	// changes nothing; the config must change.
	BlockerConfig Blocker = "config"
	// BlockerPlatform means the step's result counts on one platform only,
	// and this run is on another. Retrying here changes nothing.
	BlockerPlatform Blocker = "platform"
)

// Retryable reports whether re-running the same step unchanged could plausibly
// succeed. It is the machine-readable half of the distinction the exit codes
// expose: contention clears on its own, a missing toolchain does not.
func (b Blocker) Retryable() bool { return b == BlockerContention }

// blockerReasons render a blocker as the clause that completes
// "step <name> could not run: …" in a run-level verdict.
var blockerReasons = map[Blocker]string{
	BlockerContention:  "another process holds its lock",
	BlockerEnvironment: "its toolchain or dependencies are not installed",
	BlockerConfig:      "its compliance profile cannot run it as configured",
	BlockerPlatform:    "its result counts on another platform",
}

// Reason is the short human explanation of why the step never ran, or "" for
// BlockerNone (where there is nothing to explain — the step ran).
func (b Blocker) Reason() string { return blockerReasons[b] }

// RuleStepTimeout is the finding rule a step gets when warden stopped it
// because its timeouts: budget ran out.
const RuleStepTimeout = "step/timeout"

// StepResult is the normalized outcome of running one step, whether native or
// subprocess-backed.
type StepResult struct {
	// Platform is the platform the step ran on, set only for a step with a
	// declared one.
	Platform    string
	Environment *ExecutionEnvironment
	Contract    *ExecutionContract
	Reuse       *ExecutionReuse
	Step        StepName
	Status      StepStatus
	Findings    []Finding
	// Fixed reports whether the step mutated the worktree (auto-fix applied).
	Fixed bool
	// Summary is a short human line for TUI/CLI output.
	Summary string
	// Blocker, when set, says the step FAILED WITHOUT RUNNING for an
	// environmental reason. It is meaningful only alongside StepFail.
	Blocker Blocker
	// Outcome says whether the step actually EXECUTED, or passed without doing
	// its work — served from the input cache, or skipped because nothing was
	// configured to perform it. The zero value means executed. It is not a
	// verdict: Status alone decides the gate. It exists so the people and
	// agents reading a run are not told "review passed" about a review nobody
	// performed. OutcomeReason is the short clause explaining a non-executed
	// outcome ("no agent configured", "inputs unchanged").
	//
	// Neither field is part of the signed RunRecord or the evidence chain;
	// they are read only by delivery surfaces.
	Outcome       StepOutcome
	OutcomeReason string
	// Agent is the coding agent the step invoked, set only by a step that
	// actually ran one. Empty for a skipped or cached agent step and for every
	// non-agent step. Like Outcome it is not part of the evidence chain; a
	// profiled run's signed record reads it (see Run.StepOutcomes).
	Agent string
	// AgentBoundary is what warden observed about an agent step's execution
	// boundary under a profile that enforces one (isolation, tree guard,
	// environment); nil otherwise. It is not part of the evidence chain; a
	// profiled run's signed record carries what it observed of an agent that
	// ran (see Run.StepOutcomes and StepObservation).
	AgentBoundary *AgentBoundaryObservation
	// PredictionSavedAt is when this pass was saved as a staged prediction
	// (zero when none was). Like Outcome it is read only by delivery
	// surfaces — the background feedback document derives a prediction's
	// expiry from it — and is not part of the evidence chain.
	PredictionSavedAt time.Time
	// Workspaces is set by a per-workspace step: one entry per workspace it
	// ran for, in path order. The kernel adds one `<step>.workspace` evidence
	// record per entry, so what ran where is inside the run's evidence chain.
	Workspaces []WorkspaceOutcome
	// Observed is what a container check's workload read of its own bounds
	// (cgroup v2 limits, routes) before its command ran; nil on the host or
	// when the probe left no record. Fresh probes enter the evidence chain and
	// the signed record; cached and per-workspace aggregates do not.
	Observed *ContainerObservation
	// Deadline is the timeout warden's executor applied to this run of the
	// step, zero when it applied none. warden enforces it itself, so it is an
	// observation, not the configured value: strict@3 signs it (see
	// Run.StepDeadlines).
	Deadline time.Duration
	// TimedOut reports that the step's own budget stopped it (ADR 0019): set
	// by warden's step code from StepContext.StoppedByBudget at the moment
	// its command ended, never from a finding, so a tool's own report (a
	// SARIF ruleId, a custom step's rule) cannot claim it. The step's "timed
	// out" line, the advisory ending and the timing status all read it.
	// Local only, like ExitCode.
	TimedOut bool `json:"-"`
	// ExitCode is the command's exit status when a command step failed with
	// one; zero otherwise. Local output only (an advisory step's summary,
	// ADR 0017), so it is kept off every wire format.
	ExitCode int `json:"-"`
	// Signal names the signal that ended a failed command (#531), "SIGKILL";
	// empty when it exited with a status. Local only, like ExitCode.
	Signal string `json:"-"`
	// QuietFor is how long a failed command printed nothing before it ended
	// (#531): a hang reads differently from a sudden stop. Local only.
	QuietFor time.Duration `json:"-"`
	// FailedAttempts says how each earlier attempt of this step ended, "exit 1",
	// when warden repeated it after a failure (#597). A pass that has any is not
	// a clean one: the run warns, and the evidence chain gets one entry each.
	FailedAttempts []string `json:"-"`
	// LogPath is the owner-only file holding a failed command's complete
	// output (#531). Local only: step output can hold anything a test prints,
	// so it never goes into a note, a status or a comment.
	LogPath string `json:"-"`
	// LogError says why a failed command's output could not be kept (#531),
	// for a run warning. Local only.
	LogError string `json:"-"`
	// HookReport is what a passing step of a hook manager printed about its
	// hooks (#566), for a run notice. Local only: it is the tool's word, and a
	// hook can imitate it, so it never enters the note.
	HookReport string `json:"-"`
	// Output is what a command step printed, stdout and stderr together.
	// Local output only (an advisory step's summary, ADR 0017): it is kept
	// off every wire format and never enters the note.
	Output string `json:"-"`
	// CommandVerdict marks a failure that is the command's own result: a
	// non-zero exit, a time-out, a missing program, a scanner's findings. Only
	// such a failure may be made advisory (ADR 0017); a refusal of warden's own
	// (container bounds not observed, lock contention, a scanner version it
	// cannot vouch for) never carries it. Kept off every wire format.
	CommandVerdict bool `json:"-"`
}

// StepOutcome classifies whether a passing (or failing) step did its work. See
// StepResult.Outcome.
type StepOutcome string

const (
	// StepExecuted is the ordinary case: the step ran its command or agent.
	StepExecuted StepOutcome = "executed"
	// StepCached means an identical earlier pass was reused; nothing ran now.
	StepCached StepOutcome = "cached"
	// StepSkipped means nothing was configured to perform the step, so it
	// passed without examining the change.
	StepSkipped StepOutcome = "skipped"
	// StepAdvisory means the step ran as an advisory step (Config.Advisory,
	// ADR 0017): its result was shown and did not decide the gate, so it is
	// never reported as passed and never satisfies a required step.
	StepAdvisory StepOutcome = "advisory"
)

// ExecutionOutcome normalises Outcome for readers: an unset Outcome is
// StepExecuted, and a result carrying prediction Reuse is StepCached even when
// the step that produced it did not set the field.
func (r StepResult) ExecutionOutcome() StepOutcome {
	switch {
	case r.Outcome != "":
		return r.Outcome
	case r.Reuse != nil:
		return StepCached
	default:
		return StepExecuted
	}
}

// OutcomeNote is the non-executed outcome of one step, as delivery surfaces
// report it.
type OutcomeNote struct {
	Outcome StepOutcome `json:"outcome"`
	Reason  string      `json:"reason,omitempty"`
}

// Note returns the step's outcome note, and false when the step executed (and
// so has nothing to qualify).
func (r StepResult) Note() (OutcomeNote, bool) {
	o := r.ExecutionOutcome()
	if o == StepExecuted {
		return OutcomeNote{}, false
	}
	reason := r.OutcomeReason
	if reason == "" && r.Reuse != nil {
		reason = "matched a staged prediction"
	}
	return OutcomeNote{Outcome: o, Reason: reason}, true
}

// AgentRanLabel is what the text surfaces say of an agent step that ran and
// exited 0 (#532). Exit 0 means the agent ran, not that it approved: warden
// reads no verdict from its output. The signed record still says executed.
const AgentRanLabel = "ran, no verdict read"

// Label is the clause the text surfaces put after the step's name: the note
// of a step that passed without executing, or AgentRanLabel for an agent
// step that ran and exited 0. It is text only: no JSON value or signed field
// is derived from it.
func (r StepResult) Label() (string, bool) {
	if n, ok := r.Note(); ok {
		return n.String(), true
	}
	if r.Status == StepPass && r.Agent != "" {
		return AgentRanLabel, true
	}
	return "", false
}

// quietWorthSaying is the silence before the end worth naming: shorter is
// ordinary output pacing.
const quietWorthSaying = time.Second

// shellSignals names the signals whose 128+n exit status a shell reports for
// a child it ended, as warden's failures meet them.
var shellSignals = map[int]string{1: "SIGHUP", 2: "SIGINT", 3: "SIGQUIT", 6: "SIGABRT", 9: "SIGKILL", 11: "SIGSEGV", 13: "SIGPIPE", 14: "SIGALRM", 15: "SIGTERM"}

// SignalName names signal n as warden reports it, "SIGKILL"; one it does not
// list reads "signal n".
func SignalName(n int) string {
	if name, ok := shellSignals[n]; ok {
		return name
	}
	return fmt.Sprintf("signal %d", n)
}

// EndDescription says how a failed command ended (#531): its signal, or its
// exit status with what a shell means by it, and how long it was silent
// before. It says only what was observed: a status a shell reserves is named
// as what a shell reports, since a program may exit 137 itself, and a status
// some tool gives its own meaning (Docker's 125) is left bare. Empty for a
// pass and for a failure without a status.
func (r StepResult) EndDescription() string {
	if r.Status != StepFail {
		return ""
	}
	var d string
	switch {
	case r.Signal != "":
		d = "killed by " + r.Signal
	case r.ExitCode == 126:
		d = "exit 126: command not executable"
	case r.ExitCode == 127:
		d = "exit 127: command not found"
	case r.ExitCode > 128 && shellSignals[r.ExitCode-128] != "":
		sig := shellSignals[r.ExitCode-128]
		d = fmt.Sprintf("exit %d: what a shell reports for a process ended by %s", r.ExitCode, sig)
		if sig == "SIGKILL" {
			d = fmt.Sprintf("exit %d: what a shell reports for a process killed by SIGKILL, often out of memory", r.ExitCode)
		}
	case r.ExitCode > 0:
		d = fmt.Sprintf("exit %d", r.ExitCode)
	default:
		return ""
	}
	if r.QuietFor >= quietWorthSaying {
		d += "; no output for the last " + r.QuietFor.Truncate(time.Second).String()
	}
	return d
}

// String renders the note as the clause that follows a step name:
// "skipped, no agent configured".
func (n OutcomeNote) String() string {
	if n.Reason == "" {
		return string(n.Outcome)
	}
	return string(n.Outcome) + ", " + n.Reason
}
