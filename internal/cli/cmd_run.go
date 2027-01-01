package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/mattn/go-isatty"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/attach"
	"go.klarlabs.de/warden/internal/infrastructure/git"
	"go.klarlabs.de/warden/internal/infrastructure/gitpush"
	"go.klarlabs.de/warden/internal/infrastructure/notify"
	"go.klarlabs.de/warden/internal/service"
	"go.klarlabs.de/warden/internal/tui"
)

// Exit codes for a run that was stopped by the MACHINE rather than by the
// change. Git only cares whether the code is zero, so these are for the humans
// and the wrappers reading warden's exit status: a CI job or a retry loop must
// be able to tell "wait and try again" from "your code is wrong" from "this
// checkout was never set up", without parsing warden's prose.
//
// The values follow sysexits(3), which is what a retry wrapper is most likely to
// already understand.
const (
	// exitContention: a tool refused to start because another process holds its
	// machine-global lock, and it was still held when warden's wait budget ran
	// out. EX_TEMPFAIL — the canonical "nothing is wrong, retry later".
	exitContention = 75
	// exitEnvironment: a step's toolchain or dependencies are not installed,
	// or the config cannot run a step its compliance profile requires.
	// EX_CONFIG — deliberately NOT in the retryable range, because retrying an
	// unprepared checkout produces the identical failure forever.
	exitEnvironment = 78
)

// exitWardenPushed reports the one SUCCESS that cannot exit 0: the gate passed
// and warden performed the push itself, so git's own now-stale push must be
// stopped from racing it (§4.3 step 4). Git resolves the refs it will push
// before calling the hook and its push protocol is a compare-and-swap, so the
// hook has to fail on purpose — the push already landed.
//
// It previously shared exit 1 with "the gate rejected your change", which made
// the single most common successful outcome indistinguishable from a rejection
// for anything reading the status: retry wrappers, CI, and agents alike. The
// ambiguity was documented as a known hazard rather than removed, and it kept
// costing people the same confusion. Git only cares whether the code is zero,
// so a distinct non-zero value costs nothing and settles the question.
const exitWardenPushed = 3

// Checks passed, but the note was not published. The push may already have
// landed; callers must inspect the reported push state before retrying.
const exitProvenanceIncomplete = 4

// exitForBlocker maps a run's blocker to its process exit code. A verdict that
// is about the change rather than the environment exits 1, like any other
// failed hook.
func exitForBlocker(b domain.Blocker) int {
	switch b {
	case domain.BlockerContention:
		return exitContention
	case domain.BlockerEnvironment, domain.BlockerConfig, domain.BlockerPlatform:
		return exitEnvironment
	default:
		return 1
	}
}

// prePushExitCode decides a pre-push run's exit status. Both delivery paths (the
// TUI and the plain-stream reporter) end in this decision, so it lives here
// rather than being restated in each — the three outcomes it separates are the
// whole contract a wrapper reads:
//
//	0                  passed; git completes the push itself
//	exitWardenPushed   passed; warden pushed, git must stand down
//	exitProvenanceIncomplete  checks passed; note publication incomplete
//	1 / 75 / 78        the gate reached a verdict, or could not run
func prePushExitCode(res application.RunResult) int {
	if res.Outcome == domain.OutcomePassed {
		if res.Provenance == "missing" || res.Provenance == "local" {
			return exitProvenanceIncomplete
		}
		// A gate by hand that published pushed no branch: nothing to stand down.
		if res.ByHand {
			return 0
		}
		// exit 3 exists to stop git racing a push warden already performed. An
		// --attest-only run performs NO push, so there is nothing to stand down
		// and nothing stale to guard against: a pass is a plain success.
		//
		// Returning 3 here failed the CI step that runs it, which meant the note
		// was written and then never published — the gate passed and the commit
		// stayed unattested. It also claimed, in the exit code itself, that warden
		// had pushed a commit the forge created.
		if res.AttestOnly || res.GitCompletesPush {
			return 0
		}
		return exitWardenPushed
	}
	return exitForBlocker(res.Blocker)
}

// cmdRun handles `warden run <hook>`, the entry point the installed hook shims
// call. Its exit code drives git: a pre-commit pass exits 0 so the commit
// proceeds; a pre-push pass exits 0 when warden stood aside and left the push to
// git, and exitWardenPushed (3) when warden performed the push itself and git's
// own (now-stale) push must be stopped from racing it (§4.3 step 4). A blocked
// push exits 1, or 75/78 when the machine rather than the change stopped it.
// See prePushExitCode.
func cmdRun(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		_, _ = fmt.Fprintln(stderr, runUsage)
		return 2
	}
	if domain.IsLane(args[0]) {
		return cmdRunLane(args[0], args[1:], stdout, stderr)
	}
	hook, err := domain.ParseHook(args[0])
	if err != nil {
		return fail(stderr, err)
	}
	// --attest-only is the CI post-merge mode: gate the merged tree and write the
	// note, but leave the branch alone. --timings-json is for a runner that
	// files how long each step took (Kiln's ledger).
	opts, err := parseRunArgs(args[1:])
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "warden: %v; %s\n", err, runUsage)
		return 2
	}
	attestOnly := opts.attestOnly
	if attestOnly && hook != domain.PrePush {
		_, _ = fmt.Fprintln(stderr, "warden: --attest-only applies to pre-push (it is the hook that writes the note)")
		return 2
	}
	if opts.proofKey == domain.ProofKeyTree && hook != domain.PrePush {
		_, _ = fmt.Fprintln(stderr, "warden: --proof-key tree applies to pre-push (it is the hook that writes the note)")
		return 2
	}
	if opts.mergeResult != "" && hook != domain.PrePush {
		_, _ = fmt.Fprintln(stderr, "warden: --merge-result applies to pre-push (it is the hook that writes the note)")
		return 2
	}

	if (opts.publish || opts.local) && hook != domain.PrePush {
		_, _ = fmt.Fprintln(stderr, "warden: --publish and --local apply to pre-push (it is the hook that writes the note)")
		return 2
	}

	// The hook that was here before warden (#559). One that may not run stops
	// the commit or push now, not after a long gate.
	existing, err := newExistingHook(hook, opts, stdout, stderr)
	if err != nil {
		return fail(stderr, err)
	}
	if existing != nil && hook == domain.PreCommit {
		// First, because it may format and stage: warden checks what is
		// really committed.
		if err := existing.run(""); err != nil {
			return fail(stderr, fmt.Errorf("%w. The commit is stopped; warden's checks did not run", err))
		}
	}

	// A newer stamped release re-pins the hooks and says so; anything else
	// (a development build, a prerelease, an older or equal release) only
	// names the drift and the command (#468). Here rather than after gating:
	// the run may exit early.
	hookPins(stderr, Version)

	// A dry run publishes nothing, whatever the hook that runs warden asks for.
	var push *gitpush.Push // the git push that started this gate, if one did
	var pushErr error
	if hook == domain.PrePush {
		push, pushErr = gitpush.Find()
	}
	dry := push != nil && push.DryRun
	if dry && opts.mergeResult != "" {
		_, _ = fmt.Fprintln(stdout, "warden: dry run: nothing was published, and the merge result was not checked, because its result is only useful when published.")
		return 0
	}

	// A merge-result run gates one commit warden builds, not the push git is
	// making: it reads no pushed-ref list and never moves a branch.
	if opts.mergeResult != "" {
		return runMergeResult(opts, stdout, stderr)
	}

	// Git feeds a pre-push hook the refs being pushed on stdin; when the push
	// advances no branch — a notes-only push (e.g. refs/notes/warden), a tag, a
	// lone branch deletion, an unrelated ref — there is nothing to gate, so let
	// git complete the push instead of re-running the whole pipeline (and firing a
	// spurious notification). Only read when stdin is not a terminal: a real push
	// pipes the ref list, whereas a manual `warden run pre-push` has an interactive
	// stdin we must not block on — there we gate as before. A parse error or empty
	// payload falls through to gating (fail safe toward enforcement).
	var pushTargetBranch, pushTargetTip string
	if hook == domain.PrePush && !isatty.IsTerminal(os.Stdin.Fd()) {
		payload, err := io.ReadAll(io.LimitReader(os.Stdin, (1<<20)+1))
		if err != nil {
			return fail(stderr, err)
		}
		if len(payload) > 1<<20 {
			return fail(stderr, fmt.Errorf("push ref list exceeds limit"))
		}
		if gatable, err := pushGatable(strings.NewReader(string(payload))); err == nil && !gatable {
			_, _ = fmt.Fprintln(stdout, "warden: push advances no branch; nothing to gate.")
			if existing != nil && !dry {
				if err := existing.run(string(payload)); err != nil {
					return fail(stderr, fmt.Errorf("%w. Nothing was pushed", err))
				}
			}
			return 0
		}
		if existing != nil {
			existing.refs = string(payload)
		}
		if strings.TrimSpace(string(payload)) != "" {
			repo, err := git.Open(".")
			if err != nil {
				return fail(stderr, err)
			}
			branch, err := repo.CurrentBranch()
			if err != nil {
				return fail(stderr, err)
			}
			head, err := repo.HeadSHA()
			if err != nil {
				return fail(stderr, err)
			}
			if err := checkPushTargets(string(payload), branch, head); err != nil {
				return fail(stderr, err)
			}
			pushTargetBranch, pushTargetTip = branch, head
			dryRunUnknown(pushErr, stderr)
		}
	}

	// Derive the run's context from the interrupt signals so a Ctrl-C or
	// SIGTERM cancels the pipeline and, critically, aborts the push gate before
	// it can auto-approve (see Runner.resolvePushGate).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// And from the git push that started it: one that was withdrawn must not
	// leave a gate behind that waits, runs and publishes. An --attest-only run
	// is no part of a push.
	if attestOnly {
		push = nil
	}
	ctx, unwatch := push.Watch(ctx, watchGitEvery)
	defer unwatch()

	// A pre-push run on a real terminal gets the live TUI; the fast pre-commit
	// path and non-interactive streams (CI, agents) print inline (§4.4).
	// --attest-only is a CI mode and never wants the TUI.
	// So does a run whose timings a machine is collecting.
	// A tree-keyed run likewise: it is a runner's mode, and its notice must
	// reach the output.
	// Nor does a run that starts the existing hook: it needs the terminal.
	if hook == domain.PrePush && isInteractive() && existing == nil && !attestOnly && !opts.publish && opts.timingsPath == "" && opts.proofKey != domain.ProofKeyTree {
		return runWithTUI(ctx, hook, opts, push, stdout, stderr)
	}

	svc, err := newService(newTerminalApprover(os.Stdin, stdout))
	if err != nil {
		return fail(stderr, err)
	}
	// What git is about to commit is in the index it names. Read after the
	// existing hook, which may stage, and only here: a variable left over from
	// another hook means nothing to any other run.
	if index, named := os.LookupEnv("GIT_INDEX_FILE"); named && hook == domain.PreCommit {
		release, err := svc.Repo().UseCommitIndex(index)
		if err != nil {
			return fail(stderr, fmt.Errorf("%w. The commit is stopped; nothing was checked", err))
		}
		defer release()
	}
	svc.SetAttestOnly(attestOnly)
	svc.SetPublish(opts.publish)
	svc.SetStartedByGit(startedByGit())
	svc.SetDryRun(dry)
	svc.SetStillWanted(push.Check)
	svc.SetProofKey(opts.proofKey, opts.runner)
	if opts.proofKeyGiven {
		svc.IgnoreRunnerSetting()
	}
	svc.SetPushTarget(pushTargetBranch, pushTargetTip)
	if push != nil {
		svc.SetPushRepository(pushTargetBranch, push.Repository)
	}
	if existing != nil && hook == domain.PrePush {
		existing.repo = svc.Repo()
		svc.SetBeforePush(existing.beforePush)
	}

	// Every non-interactive gate run publishes to the attach socket, so another
	// terminal can watch it with `warden attach`, and a background `warden
	// watch --staged` sees a gate is running and stops competing with it for
	// the container engine. A pre-commit is the run it most often overlaps.
	server := startAttach(svc)
	if server != nil {
		svc.SetObserver(server)
		defer server.Close()
	}

	head, _ := svc.Repo().HeadSHA()
	res, err := svc.Run(ctx, hook)
	if err != nil {
		// An infrastructure error reaches no verdict, but the time up to it
		// was spent: report it before failing.
		renderTimings(stdout, res.Timings, res.QueuedMS)
		reportTimings(opts.timingsPath, res, err, stderr)
		return failRun(stderr, withCause(ctx, err))
	}
	sayGone(ctx, res, stderr)
	server.PublishDone(res) // nil-safe; broadcasts the outcome to any watcher
	printFindings(stdout, res.Findings)
	reportTimings(opts.timingsPath, res, nil, stderr)

	switch hook {
	case domain.PreCommit:
		return runPreCommitExit(svc, res, stdout, stderr)
	default:
		code := runPrePushExit(res, stdout)
		if dry && res.Outcome == domain.OutcomePassed {
			return 0 // git pushes nothing after it
		}
		return localExit(ctx, svc.Repo(), head, res, opts.local, code, stdout)
	}
}

// runMergeResult handles `warden run pre-push --merge-result <remote>/<base>`
// (ADR 0012): it gates the merge result a forge's update-branch would make of
// HEAD and the base, attest-only, and nothing else. HEAD is not gated again
// and no branch moves: HEAD is the pull request's head, pushed and gated
// already. Exit codes follow a pre-push run's: 0 attested (or nothing to
// attest: HEAD contains the base), 1 the gate rejected the merge result or it
// conflicts, 4 it passed but is not fully published, 75/78 the machine.
func runMergeResult(opts runOptions, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The same approver as any gate run: a rule that requires approval
	// requires it of a merge result too.
	svc, err := newService(newTerminalApprover(os.Stdin, stdout))
	if err != nil {
		return fail(stderr, err)
	}
	svc.SetProofKey(opts.proofKey, opts.runner)
	out, err := svc.AttestMergeResult(ctx, opts.mergeResult)
	ran := out.Commit != "" && out.Run.Outcome != ""
	if ran {
		printFindings(stdout, out.Run.Findings)
		reportTimings(opts.timingsPath, out.Run, err, stderr)
		runPrePushExit(out.Run, stdout) // its report; the exit code is decided below
	}
	_, _ = fmt.Fprintln(stdout, describeMergeResult(out, err))
	return mergeResultExitCode(out, err)
}

// mergeResultExitCode is a merge-result run's exit status. A run that
// stopped on the machine (a held lock, a missing toolchain) exits as any
// pre-push run does, 75 or 78, whether or not an error came with it: the
// change was not judged, and a retry wrapper must be able to tell. An error
// with no run, or a conflict, is 1.
func mergeResultExitCode(out service.MergeResultOutcome, err error) int {
	ran := out.Commit != "" && out.Run.Outcome != ""
	switch {
	case out.Conflict:
		return 1
	case ran && out.Run.Outcome != domain.OutcomePassed:
		return prePushExitCode(out.Run)
	case errors.Is(err, service.ErrMergeResultUsage):
		return 2
	case errors.Is(err, service.ErrMergeBaseUnavailable):
		return exitContention // the remote or the network: retry later
	case errors.Is(err, service.ErrMergeResultCheckout):
		return exitEnvironment // the checkout: a retry fails the same way
	case err != nil:
		return 1
	case out.UpToDate, out.Attested():
		return 0
	case ran:
		if code := prePushExitCode(out.Run); code != 0 {
			return code // the note was not published
		}
	}
	return exitProvenanceIncomplete // the note was, the merge ref was not
}

// describeMergeResult is the one line a merge-result outcome is reported in.
// Every outcome but "attested" says that nothing stands for the forge's merge.
func describeMergeResult(out service.MergeResultOutcome, err error) string {
	merge := fmt.Sprintf("the merge of %s (%s) into %s", out.BaseRef, short(out.Base), short(out.Head))
	switch {
	case err != nil && out.Commit == "":
		return "warden: merge result NOT attested: " + err.Error()
	case err != nil:
		return fmt.Sprintf("warden: merge result %s NOT attested: %v", short(out.Commit), err)
	case out.UpToDate:
		return fmt.Sprintf("warden: merge result: HEAD already contains %s; update-branch makes no merge, and HEAD's own note covers the branch", out.BaseRef)
	case out.Conflict:
		return "warden: merge result NOT attested: " + merge + " conflicts; nothing a forge makes without a person resolving it can be attested"
	case out.Run.Outcome != domain.OutcomePassed:
		return fmt.Sprintf("warden: merge result %s FAILED the gate (%s): %s; update-branch would make a commit that fails", short(out.Commit), merge, out.Run.Message)
	case out.Run.Provenance != "published":
		return fmt.Sprintf("warden: merge result %s passed, but its note was NOT published (%s): nobody else can use it", short(out.Commit), out.Run.Provenance)
	case out.Ref == "":
		return fmt.Sprintf("warden: merge result %s passed, but the commit could NOT be published for verifiers: %s", short(out.Commit), out.RefError)
	}
	return fmt.Sprintf("warden: merge result %s attested: %s, parents [%s %s]; published as %s",
		short(out.Commit), merge, short(out.Head), short(out.Base), out.Ref)
}

// startAttach opens the per-repo attach socket for a run, or returns nil when it
// can't (attach is best-effort and never fails a run).
func startAttach(svc interface{ GitDir() (string, error) }) *attach.Server {
	gitDir, err := svc.GitDir()
	if err != nil {
		return nil
	}
	return attach.NewServer(gitDir)
}

// isInteractive reports whether both stdin and stdout are a terminal, so the
// TUI has something to attach to.
func isInteractive() bool {
	return isatty.IsTerminal(os.Stdin.Fd()) && isatty.IsTerminal(os.Stdout.Fd())
}

// pushGatable reports whether a git pre-push stdin payload gives warden something
// to gate. It does when at least one branch (refs/heads/*) is being created or
// updated. Git feeds a pre-push hook one line per pushed ref:
//
//	<local ref> SP <local sha> SP <remote ref> SP <remote sha>
//
// A deletion carries an all-zero local sha, so it advances nothing. A push that
// advances no branch (notes, tags, deletions, unrelated refs) has nothing to
// gate — return false so the caller lets git complete it. Fail safe toward
// enforcement: an EMPTY or unreadable payload (a manual `warden run pre-push`, a
// test) returns true, so warden never skips a push it merely failed to parse;
// only an affirmatively-parsed, branchless ref set is skipped. Short/blank lines
// are ignored so a stray line can't wedge the hook.
func pushGatable(r io.Reader) (bool, error) {
	sc := bufio.NewScanner(r)
	sawRef := false
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 4 {
			continue
		}
		sawRef = true
		localSHA, remoteRef := fields[1], fields[2]
		if strings.HasPrefix(remoteRef, "refs/heads/") && !isZeroSHA(localSHA) {
			return true, nil
		}
	}
	if err := sc.Err(); err != nil {
		return true, err // unreadable payload: fail safe toward gating
	}
	// Refs seen but none advanced a branch → nothing to gate. No refs at all →
	// not a real push we can reason about → gate.
	return !sawRef, nil
}

// isZeroSHA reports whether s is a git null object id (all zeros), which a
// pre-push line uses for the local sha of a branch deletion.
func isZeroSHA(s string) bool {
	if s == "" {
		return false
	}
	return strings.Trim(s, "0") == ""
}

// watchGitEvery is how often a gate looks whether its git push still runs.
const watchGitEvery = time.Second

// withCause names the vanished git push as the reason of an error it led to.
func withCause(ctx context.Context, err error) error {
	if errors.Is(context.Cause(ctx), gitpush.ErrGone) && !errors.Is(err, gitpush.ErrGone) {
		return fmt.Errorf("%w (%w)", gitpush.ErrGone, err)
	}
	return err
}

// sayGone does the same for a run that ended without an error, such as one
// whose step was stopped, so that it does not read as a failed check.
func sayGone(ctx context.Context, res application.RunResult, stderr io.Writer) {
	if errors.Is(context.Cause(ctx), gitpush.ErrGone) && res.Outcome != domain.OutcomePassed {
		_, _ = fmt.Fprintf(stderr, "warden: %v\n", gitpush.ErrGone)
	}
}

// failRun reports a run that reached no verdict. A queue that ended without
// letting the gate run says "try again" (#572), and one that cannot be used
// says "repair this machine" (#577), not "your change failed".
func failRun(stderr io.Writer, err error) int {
	code := fail(stderr, err)
	if errors.Is(err, application.ErrGateQueueEnded) {
		return exitContention
	}
	if errors.Is(err, application.ErrGateQueueUnusable) {
		return exitEnvironment
	}
	return code
}

// runWithTUI drives a pre-push run under the live TUI.
func runWithTUI(ctx context.Context, hook domain.Hook, opts runOptions, push *gitpush.Push, stdout, stderr io.Writer) int {
	br := tui.NewApprover()
	svc, err := newService(br)
	if err != nil {
		return fail(stderr, err)
	}
	svc.SetStartedByGit(startedByGit())
	dry := push != nil && push.DryRun
	svc.SetDryRun(dry)
	svc.SetStillWanted(push.Check)
	if push != nil {
		branch, _ := svc.Repo().CurrentBranch()
		svc.SetPushRepository(branch, push.Repository)
	}
	if opts.proofKeyGiven {
		svc.IgnoreRunnerSetting()
	}
	head, _ := svc.Repo().HeadSHA()
	resolved, err := svc.Explain(hook, "", nil)
	if err != nil {
		return fail(stderr, err)
	}
	// Publish to the attach socket alongside the local TUI, so the run can also
	// be watched from another terminal.
	server := startAttach(svc)
	defer server.Close()
	start := time.Now()
	res, err := tui.Run(ctx, svc, br, hook, resolved.Steps, server)
	if err != nil {
		return failRun(stderr, withCause(ctx, err))
	}
	sayGone(ctx, res, stderr)
	server.PublishDone(res)
	maybeNotify(svc, res, time.Since(start))
	// Reprint the findings of a FAILED run to plain stdout, even though the TUI
	// rendered them in its final frame.
	//
	// The frame is drawn inline and redrawn in place, so a finding carrying a
	// whole `go test` output makes it taller than the terminal and everything
	// above the last screenful is lost. What survives is the tail — typically
	// the bare word `FAIL` — with the failing package, test name and assertion
	// gone. A developer then cannot tell an intermittent test from an
	// environment problem from a real failure, so the only available response is
	// to retry until green, which is exactly the habit a gate exists to prevent
	// (#114). Printing after teardown puts the full output in scrollback where
	// it can be read and pasted.
	//
	// Only on failure: a passing run has nothing to diagnose, and the TUI's
	// summary is the right level of detail for it.
	reportAfterTUI(stdout, res)
	// Exit 0 only when git is completing the push itself; otherwise warden
	// already pushed and must fail the hook so git's stale push is stopped — and
	// a run stopped by the environment says so in its code (see runPrePushExit).
	if dry && res.Outcome == domain.OutcomePassed {
		return 0 // git pushes nothing after it
	}
	return localExit(ctx, svc.Repo(), head, res, opts.local, prePushExitCode(res), stdout)
}

// reportAfterTUI prints what must outlive the TUI's final frame: a failed
// run's findings and the files holding its failed steps' full output (#531),
// then the run's warnings. The TUI already rendered the outcome itself, so it
// is not reprinted.
func reportAfterTUI(stdout io.Writer, res application.RunResult) {
	if res.Outcome != domain.OutcomePassed {
		printFindings(stdout, res.Findings)
		printFailureLogs(stdout, res)
	}
	printElsewhere(stdout, res)
	printWarnings(stdout, res)
	noteGitPushError(stdout, res)
}

// printElsewhere names the checks of a push's result that run at another time.
// They are on a line of their own, never among the steps that passed.
func printElsewhere(w io.Writer, res application.RunResult) {
	if e := res.Policy.Elsewhere; len(e) > 0 {
		_, _ = fmt.Fprintf(w, "warden: not run here: %s\n", domain.DescribeElsewhere(e))
	}
}

// printWarnings surfaces non-fatal notices from a run — currently only a
// WARDEN_ALLOW_DISCARD override naming the commits it force-pushed over. They
// are printed whatever the outcome: an override that dropped someone's work is
// exactly the thing that must not be swallowed by a failing run.
func printWarnings(w io.Writer, res application.RunResult) {
	if res.Provenance != "" {
		_, _ = fmt.Fprintf(w, "warden: provenance=%s push_performed=%t\n", res.Provenance, res.PushPerformed)
	}
	// ADR 0015 §1: a status that was meant to be posted and was not, on one
	// line a program can read. Kiln may parse it: the wording is pinned by
	// TestPrintWarnings_PinsTheNotPublishedLine. The reason is a fixed word;
	// the detail, which can quote the forge, stays in the warning below.
	if st := res.Status; st != nil && st.State == application.StatusNotPublished {
		_, _ = fmt.Fprintf(w, "warden: status=%s reason=%s\n", st.State, st.Reason)
	}
	for _, warn := range res.Warnings {
		_, _ = fmt.Fprintf(w, "warden: %s\n", warn)
	}
}

// printFailureLogs names, beside a failure, the local file holding each failed
// step's complete output (#531), in step order.
func printFailureLogs(w io.Writer, res application.RunResult) {
	for _, s := range res.Policy.Steps {
		if path, ok := res.FailureLogs[s]; ok {
			_, _ = fmt.Fprintf(w, "warden: full output of %s: %s\n", s, path)
		}
	}
}

// printRunWarnings prints the run's notices, for a hook that has no other
// line for them (pre-commit; pre-push prints them in printWarnings).
func printRunWarnings(w io.Writer, res application.RunResult) {
	for _, warn := range res.Warnings {
		_, _ = fmt.Fprintf(w, "warden: %s\n", warn)
	}
}

// noteGitPushError, on a SUCCESSFUL pre-push that warden pushed ITSELF, prints
// a heads-up that git is about to print "error: failed to push some refs".
//
// Warden has to fail the hook in that case: git pushes the ref value it
// captured before the hook ran, so letting it proceed after warden rewrote the
// branch would publish the unvalidated pre-fix commit. (Exiting 0 is worse
// still — git compare-and-swaps against its stale advertisement and the remote,
// already at the new value, hard-rejects it.) The deliberate non-zero exit is
// what makes git emit the error, so without this line a successful push ends on
// a red "error:".
//
// It stays silent when git is completing the push (nothing was rewritten): git
// then reports the real outcome and warden exits 0, so there is nothing to
// apologize for. On a real failure git's error is correct and stands.
func noteGitPushError(w io.Writer, res application.RunResult) {
	if res.ByHand {
		return // no branch was pushed, by warden or by git
	}
	if res.Outcome == domain.OutcomePassed && res.GitCompletesPush && !res.AttestOnly && prePushExitCode(res) == 0 {
		notePushAgain(w, res)
		return
	}
	if res.Outcome != domain.OutcomePassed || res.GitCompletesPush || res.AttestOnly {
		return
	}
	if prePushExitCode(res) == exitProvenanceIncomplete {
		_, _ = fmt.Fprintln(w, "warden: checks passed and the commit was pushed, but provenance is incomplete (exit 4). Repair publication before retrying the branch push.")
		return
	}
	_, _ = fmt.Fprintf(w, "warden: git will now print 'error: failed to push some refs' — that's expected, not a failure; warden already pushed the commit named above. (exit %d means exactly this: passed, warden pushed.)\n", exitWardenPushed)
}

// notePushAgain is the last line of a pass that git completes (#526). Git
// opened its connection to the remote before the hook ran, and a long gate
// can outlive it: the gate passes, the note is published, and then git's
// push fails on a dropped connection. Without this line nothing says that
// only the transport failed. It promises nothing about what a second push
// runs.
func notePushAgain(w io.Writer, res application.RunResult) {
	commit := ""
	if res.Record != nil && res.Record.CommitSHA != "" {
		commit = " for " + short(res.Record.CommitSHA)
	}
	_, _ = fmt.Fprintf(w, "warden: gate passed%s; git pushes it now. If that push fails (a dropped SSH connection, for example), run git push again.\n", commit)
}

// notifyAfter is the DEFAULT run duration above which a passing interactive
// pre-push is worth a desktop notification, used when the repo doesn't set
// `notify_after`. Shorter passing runs finish while the developer is still
// watching the terminal, so a notification then is pure noise — the point is to
// reach someone who tabbed away during a *long* gate.
const notifyAfter = 10 * time.Second

// notifyThreshold resolves the passing-run notification threshold: the repo's
// `notify_after` (e.g. "30s", "2m") when set, otherwise the notifyAfter default.
// A malformed or negative value is rejected earlier at config load (see
// Config.Validate), so a loaded config always parses here; the fallback remains
// only as defense for a Config constructed programmatically past Validate.
func notifyThreshold(cfg domain.Config) time.Duration {
	if cfg.NotifyAfter != "" {
		if d, err := time.ParseDuration(cfg.NotifyAfter); err == nil && d >= 0 {
			return d
		}
	}
	return notifyAfter
}

// shouldNotify reports whether a finished run warrants a desktop notification.
// Notifications are on unless the repo set `notify: false`. A failed/blocked
// push ALWAYS notifies — you never want to miss a gate that stopped your push,
// however fast it failed. A passing run notifies only once it ran long enough
// (notifyThreshold) that the developer may have looked away, so fast green gates
// stay silent. Pure and side-effect-free so the policy is unit-testable.
func shouldNotify(cfg domain.Config, outcome domain.Outcome, elapsed time.Duration) bool {
	if cfg.Notify != nil && !*cfg.Notify {
		return false
	}
	if outcome != domain.OutcomePassed {
		return true
	}
	return elapsed >= notifyThreshold(cfg)
}

// notifySource is the run context a notification needs to be worth reading:
// which repo and which branch the verdict is about.
type notifySource interface {
	Config() (domain.Config, error)
	Repo() *git.Repo
}

// buildNotification composes the desktop notification for a finished run. The
// verdict alone ("failed") is not enough to act on when it arrives minutes
// later on a machine with several repos open: the title says which hook reached
// which verdict, the subtitle scopes it to repo and branch, and the body
// carries the actionable detail (which step, or what was pushed). Pure, so the
// wording is unit-testable without a desktop.
func buildNotification(res application.RunResult, repo, branch string) notify.Notification {
	verdict := string(res.Outcome)
	n := notify.Notification{
		Title:  fmt.Sprintf("warden: %s %s", res.Hook, verdict),
		Body:   res.Message,
		Urgent: res.Outcome != domain.OutcomePassed,
		Group:  "warden-" + repo,
	}
	switch {
	case repo != "" && branch != "":
		n.Subtitle = repo + " · " + branch
	case repo != "":
		n.Subtitle = repo
	case branch != "":
		n.Subtitle = branch
	}
	// A bare "passed" says nothing about what stands behind it; name the checks,
	// the same way the terminal lines now do.
	if res.Outcome == domain.OutcomePassed && len(res.Policy.Steps) > 0 {
		n.Body = fmt.Sprintf("%s (%s)", n.Body, domain.DescribeSteps(res.Policy.Steps, res.StepLabels))
	}
	if n.Body == "" {
		n.Body = verdict
	}
	return n
}

// maybeNotify fires a desktop notification with the run's verdict when the run
// was long enough to have lost the developer's attention (see shouldNotify), so
// someone who tabbed away during a long pre-push learns the outcome — without
// spamming a notification after every fast gate.
func maybeNotify(svc notifySource, res application.RunResult, elapsed time.Duration) {
	cfg, err := svc.Config()
	if err != nil {
		return
	}
	if !shouldNotify(cfg, res.Outcome, elapsed) {
		return
	}
	// Repo/branch are context, not correctness: a failure to read either costs
	// the subtitle, never the notification.
	var repo, branch string
	if r := svc.Repo(); r != nil {
		repo = filepath.Base(r.Dir)
		branch, _ = r.CurrentBranch()
	}
	sendNotification(buildNotification(res, repo, branch))
}

// sendNotification is the seam that makes maybeNotify's wiring assertable.
// shouldNotify and buildNotification are pure and tested directly, but whether
// maybeNotify actually consults them — and stays silent on a config error —
// is only observable by watching for the send. Mirrors the runNotifier seam in
// the notify package, added for the same reason.
var sendNotification = notify.Send

// preCommitReporter is the slice of the service a finished pre-commit needs:
// re-apply the fix patch, and read the configured step lists so the pass line
// can say what actually ran and what is still outstanding.
type preCommitReporter interface {
	ApplyFixPatch(string) error
	StepsList() (preCommit, prePush []domain.StepName, err error)
}

// passLine renders the pre-commit pass message. A bare "pre-commit passed"
// reads as "my tree is green" even under a split policy where only the fast
// checks ran, so the line names the steps it actually ran and — when the policy
// defers others to pre-push — says so in the same breath. Pure and
// side-effect-free so the wording is unit-testable. A run whose step list is
// unknown (empty policy, or an unreadable config) degrades to the original
// unqualified line rather than asserting something it cannot back up.
//
// notes qualifies any step that passed without executing (cached, or skipped
// for want of an agent), so the line never lists a skipped review as one that ran.
func passLine(ran, prePush []domain.StepName, labels map[domain.StepName]string) string {
	if len(ran) == 0 {
		return "warden: pre-commit passed."
	}
	line := fmt.Sprintf("warden: pre-commit passed (%s)", domain.DescribeSteps(ran, labels))
	if deferred := domain.DeferredSteps(ran, prePush); len(deferred) > 0 {
		verb := "runs"
		if len(deferred) > 1 {
			verb = "run"
		}
		return fmt.Sprintf("%s — %s %s at pre-push.", line, domain.JoinSteps(deferred), verb)
	}
	return line + "."
}

// runPreCommitExit re-applies any auto-fixes to the live tree and exits 0 on a
// pass so the commit proceeds; a failure exits non-zero to abort the commit.
func runPreCommitExit(svc preCommitReporter, res application.RunResult, stdout, stderr io.Writer) int {
	for _, step := range res.Policy.Steps {
		if reuse, ok := res.ReusedSteps[step]; ok {
			_, _ = fmt.Fprintf(stdout, "warden: %s cached — matched signed staged prediction from %s\n", step, reuse.RecordedAt.UTC().Format(time.RFC3339))
		}
	}

	// Before any exit: an advisory step's report is shown beside a failure,
	// and when re-applying the fixes fails, too.
	renderAdvisories(stdout, res)
	if res.Outcome != domain.OutcomePassed {
		_, _ = fmt.Fprintf(stderr, "warden: %s\n", res.Message)
		printFailureLogs(stderr, res)
		// Beside the failure: a parallel write may be its cause (#535).
		printRunWarnings(stderr, res)
		renderTimings(stdout, res.Timings, res.QueuedMS)
		return exitForBlocker(res.Blocker)
	}
	printRunWarnings(stdout, res)
	if res.FixPatch != "" {
		if err := svc.ApplyFixPatch(res.FixPatch); err != nil {
			return fail(stderr, fmt.Errorf("re-apply fixes: %w", err))
		}
		_, _ = fmt.Fprintln(stdout, "warden: applied auto-fixes to your working tree.")
	}
	// A config we can't read costs us the deferred-steps clause, not the pass:
	// reporting is never allowed to fail a run that the gate already passed.
	_, prePush, err := svc.StepsList()
	if err != nil {
		prePush = nil
	}
	_, _ = fmt.Fprintln(stdout, passLine(res.Policy.Steps, prePush, res.StepLabels))
	renderTimings(stdout, res.Timings, res.QueuedMS)
	return 0
}

// renderAdvisories prints what each advisory step reported, in step order:
// the gate passed without it deciding, so this is the only place its output
// is shown (ADR 0017).
func renderAdvisories(w io.Writer, res application.RunResult) {
	for _, s := range res.Policy.Steps {
		if sum, ok := res.Advisories[s]; ok {
			_, _ = fmt.Fprintf(w, "warden: %s\n", sum)
		}
	}
}

// runPrePushExit reports the outcome and returns the hook's exit code. For
// symmetry with the pre-commit line the steps that ran are named, so a passing
// push says which checks stand behind it. Nothing is deferred past pre-push, so
// there is no follow-up clause to add.
//
// Exit 0 when git is completing the push: git then reports the real result and
// "did it push?" is answerable from the exit code alone. Otherwise warden
// already pushed and MUST fail the hook so git's stale push cannot proceed (see
// noteGitPushError) — the one case where a success still exits non-zero.
//
// A run BLOCKED by the environment swaps the 1 for a code that says WHY. Even
// after #89 the 1 is overloaded — a warden-performed success shares it with a
// failure — so it can carry no more information, and a retry wrapper needs to
// tell a lock it should wait out from a verdict it must not retry.
func runPrePushExit(res application.RunResult, stdout io.Writer) int {
	msg := res.Message
	if res.Outcome == domain.OutcomePassed && len(res.Policy.Steps) > 0 {
		msg = fmt.Sprintf("%s (%s)", msg, domain.DescribeSteps(res.Policy.Steps, res.StepLabels))
	}
	_, _ = fmt.Fprintf(stdout, "warden: %s\n", msg)
	printElsewhere(stdout, res)
	printFailureLogs(stdout, res)
	renderAdvisories(stdout, res)
	renderTimings(stdout, res.Timings, res.QueuedMS)
	if res.TimingsUnsigned != "" {
		_, _ = fmt.Fprintf(stdout, "warden: %s\n", res.TimingsUnsigned)
	}
	if res.TreeScopeNotice != "" {
		_, _ = fmt.Fprintf(stdout, "warden: %s\n", res.TreeScopeNotice)
	}
	printWarnings(stdout, res)
	noteGitPushError(stdout, res)
	return prePushExitCode(res)
}

// printFindings renders a run's findings. The verdict line comes first and is
// unchanged; the labeled lines below it appear only when the step supplied
// them, so a step reporting nothing extra prints exactly what it always did.
//
// rule/why/fix each get their own labeled line rather than being folded into
// the verdict line. A step's message is frequently multi-line — a compiler's own
// output, a shell error — and anything appended to it lands after the last line
// of that output rather than next to the finding, where it reads as part of the
// tool's text instead of as warden's.
func printFindings(w io.Writer, findings []domain.Finding) {
	const indent = "         "
	for _, f := range findings {
		loc := f.File
		if f.Line > 0 {
			loc = fmt.Sprintf("%s:%d", f.File, f.Line)
		}
		_, _ = fmt.Fprintf(w, "  [%s] %s %s\n", f.Severity, loc, f.Message)
		if f.Rule != "" {
			_, _ = fmt.Fprintf(w, "%srule: %s\n", indent, f.Rule)
		}
		if f.Why != "" {
			_, _ = fmt.Fprintf(w, "%swhy: %s\n", indent, f.Why)
		}
		if f.Fix == nil {
			continue
		}
		if f.Fix.Command != "" {
			_, _ = fmt.Fprintf(w, "%sfix: %s\n", indent, f.Fix.Command)
		}
		// A patch is announced, not printed. It can be hundreds of lines, and a
		// terminal mid-gate is the wrong place to review a diff.
		if f.Fix.Patch != "" {
			lines := strings.Count(strings.TrimRight(f.Fix.Patch, "\n"), "\n") + 1
			_, _ = fmt.Fprintf(w, "%sfix: a %d-line patch is available\n", indent, lines)
		}
	}
}

// Until runs can target multiple refs, reject pushes the current-branch gate
// cannot observe. A passing run must describe every branch update it permits.
func checkPushTargets(payload, branch, head string) error {
	updates := 0
	for line := range strings.SplitSeq(strings.TrimSpace(payload), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 4 {
			return fmt.Errorf("malformed pre-push ref list")
		}
		if !strings.HasPrefix(fields[2], "refs/heads/") || isZeroSHA(fields[1]) {
			continue
		}
		updates++
		if fields[1] != head || fields[2] != "refs/heads/"+branch || updates > 1 {
			return fmt.Errorf("push must update only the checked-out branch %s at %s; check out the target branch and push it separately", branch, short(head))
		}
	}
	return nil
}
