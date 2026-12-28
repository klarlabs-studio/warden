// Package application holds Warden's use-case orchestration: the pipeline
// Runner that drives a resolved policy through the axi-go kernel, and the Step
// abstraction that both native and subprocess steps satisfy. It depends on
// domain and on infrastructure ports, never the reverse.
package application

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

// FailureLogSink keeps a failed step's complete output for one run (#531).
type FailureLogSink interface {
	// Keep writes out as step's log and returns its path.
	Keep(step domain.StepName, out []byte) (string, error)
	// Close ends the run's logs, once its steps are over.
	Close() error
}

// StepLogStore sets up each run's FailureLogSink, before its first step.
type StepLogStore interface {
	ForRun(gitDir string, id domain.RunID) (FailureLogSink, error)
}

// StepContext is everything a step needs to do its work for one run. It is
// built once per run from the resolved policy and worktree, then handed to each
// step. Steps operate against WorktreeDir — never the user's live checkout.
type StepContext struct {
	Predictions         PredictionCache
	Hook                domain.Hook
	ConfigurationDigest string
	// Container is resolved once per run; nil means host execution.
	Container   *ContainerExecution
	WorktreeDir string
	// WorktreeFor, when set, returns the worktree directory a specific step must
	// run in, overriding WorktreeDir. It backs per-step worktree isolation: steps
	// in a parallel batch each get their own ephemeral worktree so a step's writes
	// can't race a sibling. A "" result (or a nil func) means use WorktreeDir (the
	// canonical worktree). It is consulted per step execution and may be called
	// concurrently, so implementations must be safe for concurrent reads.
	WorktreeFor func(domain.StepName) string
	// Selection returns the workspaces a per-workspace step runs over in this
	// run. The runner computes it before the batch holding the step starts,
	// on the tree that batch runs against (see Runner.Workspaces). It is nil
	// outside a runner, and a per-workspace step fails rather than guess. It
	// may be called concurrently.
	Selection func(domain.StepName) (*domain.WorkspaceSelection, error)
	Branch    string
	Diff      domain.DiffStats
	// Agent is the resolved coding-agent name for this step ("" = none).
	Agent string
	// AgentCommand is the resolved shell command template for Agent, or "" when
	// no command is configured (the step then advisory-skips, unless
	// AgentBoundary.RequireExecution makes that a failure).
	AgentCommand string
	// AgentBoundary is what the compliance profile enforces around this step
	// when it is an agent step; the zero value (no profile, permissive, or not
	// an agent step) enforces nothing. The runner owns isolation and the tree
	// guard; the step owns required execution and the environment.
	AgentBoundary domain.AgentBoundary
	// AutoFixBudget bounds how many times an auto-fixing step may retry its
	// fix within a single run (§5.4, resolved from auto_fix.<step>).
	AutoFixBudget int
	// Timeout is the step's max run duration; zero means no limit. A step that
	// exceeds it has its context cancelled and fails.
	Timeout time.Duration
	// Budget is when the step's own timeout runs out, as the executor applied
	// it; zero when none (ADR 0019). BudgetCutByCaller is set when a deadline
	// of the caller's ends at or before it: an expiry is then the caller's,
	// never the step's own.
	Budget            time.Time
	BudgetCutByCaller bool
	// Commands maps shell-backed steps (lint, test) to their command line.
	Commands map[string]string
	// Diagnostics is the repo-relative SARIF file this step's command
	// declares it writes (Config.Diagnostics), or "" when none. A shell step
	// reads it only when the command fails.
	Diagnostics string
	// Remote is the git remote the run publishes to (usually "origin"). Steps
	// that reason about the integration point need it to name a remote ref.
	Remote string
	// PushTarget is where git's push goes, a remote's name or a URL. Empty means
	// that nobody knows. A URL can hold a password: never print it.
	PushTarget string
	// PRBase is the branch a pull request from here would target
	// (domain.PRConfig.Base), or "" when the repo does not say. It names the
	// INTEGRATION point, which is what a rebase should target — as opposed to
	// the branch's own remote-tracking ref (see RebaseStep).
	PRBase string
	// AttestOnly echoes Settings.AttestOnly. A step that would rewrite the
	// tree as part of its job (rebase) must not: the run attests the commit it
	// was handed, and the runner refuses a note for any other tree.
	AttestOnly bool
	// SecurityScan is the resolved security-scan gate configuration (delta vs
	// total, base ref, scanner version check).
	SecurityScan domain.SecurityScanConfig
	// BuildCacheDir is a warden-owned directory, stable across runs, where a
	// toolchain's build cache is redirected so a fresh worktree does not force a
	// cold rebuild. Empty disables the redirection entirely — it is an
	// optimization, and a step must behave identically without it.
	BuildCacheDir string
	// BuildCacheLock is the open file that carries the run's hold on
	// BuildCacheDir. A step gives it to the command it points at that
	// directory (see BuildCacheHold). Nil when there is nothing to give.
	BuildCacheLock *os.File
	// FailureLogs keeps the complete output of a failed step for this run
	// (#531). Nil keeps none: under --attest-only, or when the clone's git
	// dir is unknown. What it keeps is never published: only its path is
	// printed.
	FailureLogs FailureLogSink
	// LastOutput, when set, is stamped with the time of every write a command
	// makes to its output, so a failure can say how long it was silent
	// before it ended (#531).
	LastOutput *atomic.Int64
	// PriorFindings carries findings from earlier steps, so a step can react
	// to what came before (mirrors the wire protocol's prior_findings).
	PriorFindings []domain.Finding
	// OnOutput, when set, receives each line the step emits on stdout/stderr as
	// it runs, for a live output tail. It is called from the step's own
	// goroutine and may run concurrently with other steps' callbacks, so it must
	// be quick and concurrency-safe. Nil disables streaming (the default,
	// non-interactive path).
	OnOutput func(line string)
	// Stream is the runner-provided, step-tagged sink the kernel binds into each
	// step's OnOutput. Steps use OnOutput, not this.
	Stream func(step domain.StepName, line string)
}

// Step is one unit of the pipeline. Built-in steps are native Go
// implementations; custom steps are adapted from a subprocess. A Step must be
// side-effect-confined to sc.WorktreeDir.
type Step interface {
	// Name is the step's stable identifier, matching its config/policy name.
	Name() domain.StepName
	// Run executes the step against the worktree and reports a normalized
	// result. A returned error is an operational failure (the step could not
	// run); a StepFail status is a policy failure (the step ran and rejected).
	Run(ctx context.Context, sc StepContext) (domain.StepResult, error)
}

// Registry resolves a step name to its implementation. The runner consults it
// to assemble the actions for a run; an unknown built-in name is a
// configuration error surfaced early.
type Registry map[domain.StepName]Step

// ErrContainerUnavailable is returned (wrapped) when a container-configured run
// finds no reachable engine with the image present. It describes the machine,
// not the change, so a background watcher retries instead of recording it as
// the snapshot's result.
var ErrContainerUnavailable = errors.New("container execution unavailable")

// ContainerExecution carries the selected engine and inspected image identity.
// Binary is the discovered CLI path; Environment is signed only for checks that
// actually executed in this environment.
type ContainerExecution struct {
	// Reference is what the engine is told to run. For Apple it is the
	// canonical local image name; the created container is inspected before
	// starting to reject tag movement. For Docker-compatible engines it is an
	// immutable, content-addressed reference that discovery proved resolves to
	// Environment.ImageID: the config ID (classic Docker store, Podman), the
	// image's target digest (nerdctl, which cannot run a config ID), or on
	// Docker's containerd store the platform manifest digest itself or the
	// index digest that, with --platform, selects it.
	Reference   string
	Binary      string
	Environment domain.ExecutionEnvironment
	// Rootless reports that the engine runs containers in a user namespace
	// owned by the invoking user, where container root maps to that user.
	Rootless bool
	// Limits are the resource limits requested for each container; the zero
	// value requests none. Selection refuses a runtime that cannot apply
	// them, so a request is never dropped silently.
	Limits domain.ExecutionLimits
	// RequireObservedBounds fails a check whose initial limits were not observed.
	RequireObservedBounds bool
}

// PredictionCache holds recent signed local successes for exact staged inputs.
type PredictionCache interface {
	Lookup(domain.StepName, string, domain.ExecutionContract) *domain.ExecutionReuse
	// Record saves a pass and returns when it was recorded (its expiry is
	// that time plus domain.PredictionTTL); false when nothing was saved.
	Record(domain.StepName, string, domain.ExecutionContract) (time.Time, bool)
}

// StoppedByBudget reports whether a command that failed and ended at ended was
// stopped by the step's own budget (ADR 0019): it ended only once that budget
// had run out, and no deadline of the caller's came first. It is decided from
// when the command ended, never from the context afterwards, so a command
// that failed by itself just before the deadline is not read as stopped by
// it. The one source for the step's "timed out" line and its timing status.
func (sc StepContext) StoppedByBudget(ended time.Time) bool {
	return !sc.Budget.IsZero() && !sc.BudgetCutByCaller && !ended.Before(sc.Budget)
}
