// Package steps holds Warden's built-in step implementations. Each satisfies
// application.Step and confines its side effects to the run's worktree.
package steps

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/git"
	"go.klarlabs.de/warden/internal/infrastructure/proc"
)

// ShellStep runs a configured shell command (lint, test) in the worktree. A
// zero exit is a pass; any non-zero exit fails the step with the command's
// combined output captured as a finding, so the developer sees exactly why.
type ShellStep struct {
	name domain.StepName
	// cmdKey is the key into StepContext.Commands (e.g. "lint", "test").
	cmdKey string
}

// keptOutputLimit bounds the output a command step keeps on its result. It is
// the advisory limit, so the output is cut once and its left-out count is true.
const keptOutputLimit = advisoryOutputLimit

// NewShellStep binds a step name to the command key it runs.
func NewShellStep(name domain.StepName, cmdKey string) ShellStep {
	return ShellStep{name: name, cmdKey: cmdKey}
}

func (s ShellStep) Name() domain.StepName { return s.name }

func (s ShellStep) Run(ctx context.Context, sc application.StepContext) (domain.StepResult, error) {
	command := sc.Commands[s.cmdKey]
	if strings.TrimSpace(command) == "" {
		// No command configured: the step is a no-op pass rather than a hard
		// failure, so a repo can adopt Warden before wiring every command. It is
		// marked SKIPPED: nothing examined the change, and a profiled run's
		// signed record must not state that this step executed.
		return domain.StepResult{
			Step:          s.name,
			Status:        domain.StepPass,
			Outcome:       domain.StepSkipped,
			OutcomeReason: "no command configured",
			Summary:       string(s.name) + ": no command configured, skipped",
		}, nil
	}

	contract, captureErr := captureExecutionContract(ctx, sc, command)
	if captureErr != nil && sc.OnOutput != nil {
		sc.OnOutput("warden: execution contract unavailable: " + captureErr.Error())
	}
	var base string
	if sc.Predictions != nil && sc.Hook == domain.PreCommit && contract != nil && ctx.Err() == nil {
		if value, err := contractGit(ctx, sc.WorktreeDir, "rev-parse", "HEAD"); err == nil {
			base = strings.TrimSpace(string(value))
		}
		if domain.ValidTreeSHA(base) {
			if reuse := sc.Predictions.Lookup(s.name, base, *contract); reuse != nil && ctx.Err() == nil {
				return domain.StepResult{Step: s.name, Status: domain.StepPass, Reuse: reuse, Summary: string(s.name) + " (cached — staged prediction matched)"}, nil
			}
		}
	}
	stamp := stampDiagnostics(sc.WorktreeDir, sc.Diagnostics)
	sc.LastOutput = new(atomic.Int64)
	started := time.Now()
	out, observed, err, contended := s.runInObserved(ctx, sc, sc.WorktreeDir, command)
	ended := time.Now()
	cleanupNote, err := splitCleanup(err)
	res := s.resultFor(sc, out, err, contended)
	// Kept for an advisory step's summary; bounded, since every command step
	// carries it to the end of the run.
	res.Output = keepEnds(string(out), keptOutputLimit)
	s.addDiagnostics(sc, &res, stamp)
	if cleanupNote != "" {
		res.Summary += "; " + cleanupNote
		if sc.OnOutput != nil {
			sc.OnOutput("warden: " + cleanupNote)
		}
	}
	if sc.Container != nil {
		env := sc.Container.Environment
		res.Environment = &env
		res.Observed = observed
		s.reportShortfalls(sc, &res, observed)
	}
	// After every way the step can fail, its own shortfalls included (#531).
	if res.Status == domain.StepFail {
		res.QuietFor = quietBeforeEnd(started, ended, sc.LastOutput.Load())
		s.keepFailureLog(sc, &res, out)
	}
	if res.Status == domain.StepPass {
		res.HookReport = hookReport(s.name, string(out))
		res.Contract = finishExecutionContract(ctx, sc, contract)
		if sc.Predictions != nil && res.Contract != nil && domain.ValidTreeSHA(base) && !res.Fixed && len(res.Findings) == 0 && ctx.Err() == nil {
			if savedAt, ok := sc.Predictions.Record(s.name, base, *res.Contract); ok {
				res.PredictionSavedAt = savedAt
				res.Summary += "; staged prediction saved"
			} else {
				res.Summary += "; prediction could not be saved"
			}
		}
	}
	return res, nil
}

// addDiagnostics adds the results of the SARIF file the step declares
// (Config.Diagnostics) to a failing result, beside the command's verbatim
// output, and says in the summary what it read or why it read nothing.
//
// Only a failure that the command itself produced is read. A pass is left
// untouched, so the exit status stays the only verdict and len(Findings) == 0
// keeps a pass eligible for a staged prediction. A step that never ran (lock
// contention, a missing toolchain) wrote no report to read.
func (s ShellStep) addDiagnostics(sc application.StepContext, res *domain.StepResult, stamp diagnosticsStamp) {
	if sc.Diagnostics == "" || res.Status != domain.StepFail || res.Blocker != domain.BlockerNone {
		return
	}
	findings, note := ingestDiagnostics(sc.WorktreeDir, sc.Diagnostics, stamp)
	res.Findings = append(res.Findings, findings...)
	res.Summary += "; diagnostics: " + note
	if sc.OnOutput != nil {
		sc.OnOutput("warden: diagnostics: " + note)
	}
}

// exitDescription renders how a command ended, for a message that has nothing
// else to go on. A status is more use than "failed": 137 says it was killed,
// 1 says it ran and disagreed.
func exitDescription(err error) string {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return strconv.Itoa(ee.ExitCode())
	}
	return "without a status"
}

// exitCode is err's exit status, or 0 when the command did not exit with one.
func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() > 0 {
		return ee.ExitCode()
	}
	return 0
}

// silentFailureWhy explains a failure that printed nothing, from the one fact
// left: how the command exited.
//
// The two cases read alike and mean opposite things. An ordinary status is a
// command that ran to the end and said no — a check that reports only through
// its exit code, like `test -z "$(gofmt -l .)"`, which captures the very list
// that would explain it. No status, or one in the shell's reserved range, is a
// command that did not get to finish. Telling the author of the first that
// their command "was probably killed" sends them looking for a timeout or a
// memory limit when the answer is in their own tree.
func silentFailureWhy(err error) string {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if code := ee.ExitCode(); code > 0 && code < 126 {
			return "The command ran to completion and exited " + strconv.Itoa(code) + " without writing " +
				"to stdout or stderr, so it rejected the change and did not say why. Checks that " +
				"report only through their exit status do this — a `test -z \"$(…)\"` or `grep -q` " +
				"that captures the output which would have explained it. Run the command by hand " +
				"in the repository to see what it found, and consider changing it to print that."
		}
	}
	return "The command failed without writing to stdout or stderr, and did not exit with an " +
		"ordinary status, so it was most likely killed rather than finished — a timeout, an " +
		"out-of-memory kill, a lost race for a tool's lock — or it could not be started. " +
		"Running it by hand is the fastest way to see what it would have said."
}

// resultFor turns a finished command into the step's normalized result. It is
// separate from Run so a step that wraps a shell command with extra
// interpretation (see SecurityScanStep) can still fall back to exactly this
// behavior when its own interpretation is unavailable — one definition of what
// a failing command means, not two that can drift.
func (s ShellStep) resultFor(sc application.StepContext, out []byte, err error, contended bool) domain.StepResult {
	if err != nil {
		msg := strings.TrimSpace(string(out))
		summary := string(s.name) + " failed"
		blocker := domain.BlockerNone
		// rule/why/fix carry the machine-readable half of what the prose below
		// already says. The step knows exactly which of the four failure modes it
		// hit and, in the environmental cases, the command that resolves it —
		// leaving that only in the message forces every reader to parse it back
		// out of English.
		var rule, why string
		var fix *domain.Fix
		timedOut := stoppedByBudget(err)
		envFail, missingToolchain := detectEnvFailure(string(out), sc.WorktreeDir)
		switch {
		// The step's own budget stopped the command: say so plainly, since the
		// command's own output rarely explains a kill.
		case timedOut:
			msg = string(s.name) + " timed out after " + sc.Timeout.String()
			if trimmed := strings.TrimSpace(string(out)); trimmed != "" {
				msg += "\n" + trimmed
			}
			summary = string(s.name) + " timed out"
			rule = domain.RuleStepTimeout
			why = "The step exceeded its configured timeout and was killed, so it never reached a " +
				"verdict about your change. Either the command genuinely hangs, or the budget is " +
				"too tight for this repo."
			fix = &domain.Fix{Command: "# raise the budget in .warden.yaml, e.g. timeouts: { " +
				string(s.name) + ": \"10m\" }"}
		// The command never ran: another process still held its lock when the
		// wait budget ran out. The gate still fails — "I could not check" is not
		// "the tree is clean" — but it must not claim the tree is dirty.
		case contended:
			blocker = domain.BlockerContention
			summary = string(s.name) + " could not run (lock contention)"
			msg = string(s.name) + " could not run: another process held its lock for " +
				contentionBudget.String() + ". Nothing is wrong with your tree — wait for the other " +
				"run to finish and retry.\n" + parallelRunnerHint(sc.Commands[s.cmdKey]) + msg
			rule = "step/lock-contention"
			why = "The tool refused to start because another copy of itself holds a machine-global " +
				"lock. That is not a verdict on your tree — the check never ran — and it clears on " +
				"its own once the other run finishes."
			// golangci-lint's lock guards a SHARED cache, and warden already gives
			// each run its own, so the thing the lock protects is protected
			// twice. Naming the flag turns a recurring annoyance into a one-line
			// config change.
			if hint := parallelRunnerHint(sc.Commands[s.cmdKey]); hint != "" {
				fix = &domain.Fix{Command: "# add --allow-parallel-runners to the " +
					string(s.name) + " command in .warden.yaml"}
			}
		// The command failed and wrote nothing. Without this the finding carries
		// an empty message, an empty location and no rule, and prints as
		//
		//     [high]
		//     warden: step lint failed
		//
		// which names neither what failed nor why — the reader is told to fix
		// something and given no way to begin. Observed when golangci-lint lost
		// a race for its machine-global lock and exited without writing to
		// either stream.
		//
		// This is last in the switch on purpose: the cases above recognize a
		// specific silence and can say more about it. This one only knows that
		// there was silence, which is still worth saying out loud.
		case msg == "":
			msg = string(s.name) + " exited " + exitDescription(err) + " and printed nothing"
			summary = string(s.name) + " failed silently"
			rule = "step/no-output"
			why = silentFailureWhy(err)
		// The command never ran either, for the other environmental reason: the
		// executable it needs is not installed. Same rule — fail, but say what is
		// actually wrong, and name the command that fixes it.
		case missingToolchain:
			blocker = domain.BlockerEnvironment
			summary = string(s.name) + " could not run (missing toolchain)"
			msg = envFail.message(string(s.name)) + "\n" + msg
			rule = "step/missing-toolchain"
			why = "The step's executable or dependencies are not present in the validation " +
				"worktree, so the command never ran. Retrying changes nothing until the install " +
				"below has happened."
			// detectEnvFailure already derived the install command from the
			// lockfile actually present, so hand it over as a fix rather than
			// only mentioning it mid-paragraph.
			if envFail.Remediation != "" {
				fix = &domain.Fix{Command: envFail.Remediation}
			}
		}
		// The machine's state, reported BESIDE the verdict and never instead of
		// it. A step that fails on a starved box looks exactly like one that
		// fails because the code is broken, and "step test failed" is a claim
		// about the change — which, on a box carrying 10.9x its cores, was false
		// (#249).
		//
		// Deliberately not a reclassification. A timeout under load is still
		// indistinguishable from a deadlock: an infinite loop times out too, and
		// sooner when starved. Mapping it to EX_TEMPFAIL would tell an author
		// their genuine hang was a busy machine — the same over-claim pointed the
		// other way. So the verdict, the status and the exit code are untouched;
		// only the evidence a human needs to judge it is added.
		//
		// Only when heavily oversubscribed. A caveat printed beneath every
		// failure is a caveat nobody reads, and most failures ARE about the code.
		// Into WHY, not Message. Message is the tool's own output, verbatim —
		// callers and tests rely on that, and warden's commentary does not
		// belong inside another program's words. Appending there also made
		// Message vary with machine load between two runs of the same failure,
		// which warden's own gate caught immediately by red-lining two tests
		// that assert the output survives intact.
		if caveat := loadCaveat(proc.CurrentLoad()); caveat != "" {
			if why != "" {
				why += " "
			}
			why += caveat
		}
		return domain.StepResult{
			Step:   s.name,
			Status: domain.StepFail,
			Findings: []domain.Finding{{
				Severity: domain.SeverityHigh,
				Message:  msg,
				Rule:     rule,
				Why:      why,
				Fix:      fix,
			}},
			Summary:  summary,
			Blocker:  blocker,
			TimedOut: timedOut,
			ExitCode: exitCode(err),
			Signal:   signalOf(err),
			// The command's own result, unless it never got to run because
			// another process held its lock.
			CommandVerdict: blocker != domain.BlockerContention,
		}
	}
	return domain.StepResult{
		Step:    s.name,
		Status:  domain.StepPass,
		Summary: string(s.name) + " passed",
	}
}

// contentionBudget bounds how long a step waits out another process's lock
// before giving up. A contending run is nearly always a linter the developer
// started moments earlier in another terminal (or an editor/LSP integration),
// and those finish well inside a minute — long enough to absorb the common
// case, short enough that a genuinely wedged holder does not silently stall
// every commit. A var so tests can shrink it rather than wait a real minute.
var contentionBudget = 60 * time.Second

// contentionPoll is how long to wait between retries. A tool that refuses on a
// lock exits immediately, so re-probing is cheap and a short interval keeps the
// step responsive the moment the lock frees.
var contentionPoll = 2 * time.Second

// runIn runs command in dir, retrying while the failure is another process
// holding the tool's lock rather than a real finding. It reports the last
// output and error plus whether the run ended still contended.
//
// dir is a parameter rather than always sc.WorktreeDir because a step may need
// to run the same command against a second tree — the security scan does, to
// see what the base commit already reported — and it must do so through the
// identical execution path (same shell, same env, same contention handling) or
// the two results are not comparable.
//
// The gate's job is to answer "is this tree clean", and a tool that declined to
// start has not answered it. Waiting briefly turns the overwhelmingly common
// case — a linter still running in the next terminal — from a spurious red gate
// into a slightly slower green one, without ever converting a genuine failure
// into a pass: only output matching a narrow contention signature is retried,
// and exhausting the budget still fails the step.
func (s ShellStep) runIn(ctx context.Context, sc application.StepContext, dir, command string) (out []byte, err error, contended bool) {
	out, _, err, contended = s.runInObserved(ctx, sc, dir, command)
	return out, err, contended
}

// runInObserved is runIn that also returns what a container workload observed
// of its bounds on the attempt whose output is returned (nil on the host).
func (s ShellStep) runInObserved(ctx context.Context, sc application.StepContext, dir, command string) (out []byte, observed *domain.ContainerObservation, err error, contended bool) {
	deadline := time.Now().Add(contentionBudget)
	for attempt := 0; ; attempt++ {
		// Run through the shell so configured commands may use pipes and globs,
		// matching how a developer would run them.
		if sc.Container != nil {
			out, observed, err = runContainer(ctx, sc, dir, command)
		} else {
			cmd := exec.CommandContext(ctx, "sh", "-c", command)
			cmd.Dir = dir
			cmd.Env = stepEnv(sc)
			inheritCacheHold(cmd, sc)
			proc.Isolate(cmd)
			out, err = runCaptured(cmd, sc)
		}
		err = budgeted(sc, err, time.Now())
		afterCommand()
		if err == nil || !isContention(string(out)) {
			return out, observed, err, false
		}
		// A cancelled/timed-out context must surface as itself, not as contention.
		if ctx.Err() != nil || time.Now().After(deadline) {
			return out, observed, budgeted(sc, err, time.Now()), ctx.Err() == nil
		}
		if attempt == 0 && sc.OnOutput != nil {
			// Say why the step appears to hang — once, not on every retry.
			sc.OnOutput("warden: another process holds " + string(s.name) + "'s lock, waiting…")
		}
		select {
		case <-ctx.Done():
			// The budget may have ended during the wait: the step was then
			// stopped by it, whatever the last attempt said.
			return out, observed, budgeted(sc, err, time.Now()), false
		case <-time.After(contentionPoll):
		}
	}
}

// scrubbedEnv is the process environment with git's hook variables
// (GIT_INDEX_FILE, GIT_DIR, …) removed. It is the baseline for EVERY subprocess
// a step starts, because every one of them runs with its working directory
// inside the disposable worktree, where `.git` is a gitfile rather than a
// directory. Git exports those variables to hook processes with paths relative
// to the live checkout, so a subprocess that inherits them resolves `.git/index`
// through the gitfile and dies with ENOTDIR — or, worse, quietly reads the live
// repo's index instead of the worktree it was asked to judge (#205).
func scrubbedEnv() []string { return git.ScrubHookEnv(os.Environ()) }

// stepEnv augments the process environment with WARDEN_* variables so a command
// can scope itself to what changed — the primitive for incremental checks. For
// example: `go test $(echo "$WARDEN_CHANGED_FILES" | ...)`. The full change set
// (not just a per-step subset) is exposed; scoping is the command's choice.
func stepEnv(sc application.StepContext) []string {
	env := scrubbedEnv()
	// Pin golangci-lint's cache to a per-worktree dir. golangci caches analysis
	// results keyed to absolute paths; because each run uses a fresh random
	// worktree, a shared cache returns results referencing a deleted worktree
	// path — so `//nolint` directives aren't honored and it reports phantom
	// failures. A per-worktree cache (a deterministic sibling, cleaned by
	// Worktree.Remove) keeps each run's cache self-consistent. Empty
	// WorktreeDir (e.g. a step run outside a worktree) leaves the default.
	if sc.WorktreeDir != "" {
		env = append(env, "GOLANGCI_LINT_CACHE="+sc.WorktreeDir+"-golangci-cache")
	}
	// Redirect compiled-language build caches to a location that survives the
	// worktree, so a gated push does not recompile the world every time. See
	// buildcache.go for why this is a redirection rather than a copy.
	env = append(env, buildCacheEnv(sc.BuildCacheDir, sc.WorktreeDir, env)...)
	env = append(env, stepInputs(sc)...)
	return env
}

func stepInputs(sc application.StepContext) []string {
	return []string{
		"WARDEN_HOOK=" + sc.Hook.ConfigKey(),
		"WARDEN_BRANCH=" + sc.Branch,
		"WARDEN_CHANGED_FILES=" + strings.Join(sc.Diff.Paths, "\n"),
		"WARDEN_FILES_TOUCHED=" + strconv.Itoa(sc.Diff.FilesTouched),
		"WARDEN_LINES_CHANGED=" + strconv.Itoa(sc.Diff.LinesChanged),
	}
}

// loadCaveat renders the machine's state for a FAILED step, or "" when there is
// nothing worth saying.
//
// Pure, and separate from the reading, so both the threshold and the wording
// are testable without a loaded machine. The syscall stays one line at the call
// site; everything that decides anything is here.
//
// It never changes a verdict. A step that failed still failed, the status is
// still StepFail and the exit code is unchanged — this only supplies the
// context a human needs to judge whether the failure was about the code. A
// timeout under load remains indistinguishable from a deadlock (an infinite
// loop times out too, and sooner when starved), so inferring the cause would be
// the same over-claim as the one #249 reported, facing the other way.
func loadCaveat(load proc.Load) string {
	if !load.Contended() {
		return ""
	}
	return "This ran at " + load.String() + " — roughly " +
		strconv.FormatFloat(load.Ratio(), 'f', 1, 64) + "x oversubscribed. " +
		"A wall-clock failure here may be the machine rather than your change; warden " +
		"cannot tell which, so the verdict above stands. Re-run on a quiet machine " +
		"before concluding the code is at fault."
}

// reportShortfalls says, in the step's summary and live output, where what the
// container observed falls short of the limits and network it was given. It
// changes the verdict only under a profile requiring observed bounds. The
// observation can enter signed provenance; requested limits never replace it.
func (s ShellStep) reportShortfalls(sc application.StepContext, res *domain.StepResult, observed *domain.ContainerObservation) {
	var o domain.ContainerObservation
	if observed != nil {
		o = *observed
	}
	shortfalls := o.Shortfalls(sc.Container.Limits, sc.Container.Environment.Network)
	if sc.Container.RequireObservedBounds {
		shortfalls = append(shortfalls, o.BoundedShortfalls()...)
	}
	if len(shortfalls) == 0 {
		return
	}
	if sc.Container.RequireObservedBounds {
		// warden's own refusal, which an advisory step never turns into a
		// pass, whatever the command did.
		res.Status = domain.StepFail
		res.CommandVerdict = false
	}
	line := "not observed as requested: " + strings.Join(shortfalls, "; ")
	res.Summary += "; " + line
	if sc.OnOutput != nil {
		sc.OnOutput("warden: " + string(s.name) + " container bounds " + line)
	}
}

// budgetKill is a command error that the step's own budget caused: the
// command ended only once that budget had run out (ADR 0019).
type budgetKill struct{ err error }

// budgeted marks err as the step's own budget's doing when that budget had
// run out by ended, the moment the step stopped trying (ADR 0019). It is the
// one place a step's error becomes a timeout: after its command, during a
// wait for a lock, during a wait for a workspace slot, and for an agent. A
// deadline of the caller's or a plain cancel is left as it is
// (StepContext.StoppedByBudget).
func budgeted(sc application.StepContext, err error, ended time.Time) error {
	var kill *budgetKill
	if err == nil || errors.As(err, &kill) || !sc.StoppedByBudget(ended) {
		return err
	}
	return &budgetKill{err: err}
}

// stoppedByBudget reports whether budgeted marked err.
func stoppedByBudget(err error) bool {
	var kill *budgetKill
	return errors.As(err, &kill)
}

func (b *budgetKill) Error() string { return b.err.Error() }
func (b *budgetKill) Unwrap() error { return b.err }

// afterCommand runs right after a step's command ends and its budget is
// judged. Tests use it to let the deadline pass before the result is built.
var afterCommand = func() {}
