package cli

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// Exit 1 already means two different things on pre-push (passed-and-pushed, and
// failed), so it can carry no more information. A wrapper that retries on a lock
// must not also retry a rejected change, and must not retry a checkout that was
// never set up — hence three distinct codes.
func TestExitForBlocker(t *testing.T) {
	cases := []struct {
		blocker domain.Blocker
		want    int
	}{
		{domain.BlockerNone, 1},
		{domain.BlockerContention, exitContention},
		{domain.BlockerEnvironment, exitEnvironment},
	}
	for _, tc := range cases {
		if got := exitForBlocker(tc.blocker); got != tc.want {
			t.Errorf("exitForBlocker(%q) = %d, want %d", tc.blocker, got, tc.want)
		}
	}
	if exitContention == exitEnvironment {
		t.Error("the two blockers must not share a code: one is worth retrying, the other never is")
	}
	// Neither may collide with the codes that already mean something else —
	// including exitWardenPushed, which is a SUCCESS and must never be confused
	// with a run the machine stopped.
	for _, taken := range []int{0, 1, 2, exitWardenPushed} {
		if exitContention == taken || exitEnvironment == taken {
			t.Errorf("blocker code collides with the existing exit code %d", taken)
		}
	}
}

func TestPrePushExit_BlockerPicksTheCode(t *testing.T) {
	cases := map[domain.Blocker]int{
		domain.BlockerNone:        1,
		domain.BlockerContention:  exitContention,
		domain.BlockerEnvironment: exitEnvironment,
	}
	for blocker, want := range cases {
		var out bytes.Buffer
		res := application.RunResult{
			Outcome: domain.OutcomeFailed,
			Message: "step lint could not run",
			Blocker: blocker,
		}
		if got := runPrePushExit(res, &out); got != want {
			t.Errorf("blocker %q: exit = %d, want %d", blocker, got, want)
		}
	}
}

// The blocker codes must not disturb what #89 established: a pass exits 0 when
// git completed the push, and non-zero in the one case where warden pushed
// itself — now exitWardenPushed rather than 1, so that success is distinguishable
// from a rejection.
func TestPrePushExit_PassIsUnaffectedByTheBlockerCodes(t *testing.T) {
	var out bytes.Buffer
	gitPushed := application.RunResult{Outcome: domain.OutcomePassed, Message: "pushed", GitCompletesPush: true}
	if got := runPrePushExit(gitPushed, &out); got != 0 {
		t.Errorf("exit = %d, want 0 when git completed the push", got)
	}
	out.Reset()
	wardenPushed := application.RunResult{Outcome: domain.OutcomePassed, Message: "pushed"}
	if got := runPrePushExit(wardenPushed, &out); got != exitWardenPushed {
		t.Errorf("exit = %d, want %d when warden pushed and git's stale push must be stopped", got, exitWardenPushed)
	}
}

// A passing run that warden pushed must not be reported with the code that means
// "the gate rejected your change". This is the whole point of the split: the two
// outcomes shared exit 1, so nothing reading the status could tell the most
// common success from a failure.
func TestPrePushExit_WardenPushedIsNotConfusableWithRejection(t *testing.T) {
	var out bytes.Buffer
	wardenPushed := application.RunResult{Outcome: domain.OutcomePassed, Message: "pushed"}
	rejected := application.RunResult{Outcome: domain.OutcomeFailed, Message: "step lint failed"}

	pushed := runPrePushExit(wardenPushed, &out)
	out.Reset()
	failed := runPrePushExit(rejected, &out)

	if pushed == failed {
		t.Fatalf("a warden-performed push and a rejection both exit %d; they must differ", pushed)
	}
	if pushed == 0 {
		t.Error("a warden-performed push must still exit non-zero so git's stale push is stopped")
	}
}

type stubPreCommitReporter struct{}

func (stubPreCommitReporter) ApplyFixPatch(string) error { return nil }
func (stubPreCommitReporter) StepsList() ([]domain.StepName, []domain.StepName, error) {
	return nil, nil, nil
}

func TestPreCommitExit_BlockerPicksTheCode(t *testing.T) {
	var out, errb bytes.Buffer
	res := application.RunResult{
		Outcome: domain.OutcomeFailed,
		Message: "step lint could not run: another process holds its lock",
		Blocker: domain.BlockerContention,
	}
	if got := runPreCommitExit(stubPreCommitReporter{}, res, &out, &errb); got != exitContention {
		t.Errorf("exit = %d, want %d", got, exitContention)
	}
	if !strings.Contains(errb.String(), "could not run") {
		t.Errorf("stderr should carry the honest reason: %q", errb.String())
	}
}

// The regression from #90: the top-level verdict said "step lint failed" even
// after the step itself had correctly reported contention, so the developer
// still read it as "your code is broken".
func TestRunVerdict_NamesTheObstacleNotTheStep(t *testing.T) {
	cases := map[domain.Blocker]string{
		domain.BlockerNone:        "step lint failed",
		domain.BlockerContention:  "step lint could not run: another process holds its lock",
		domain.BlockerEnvironment: "step lint could not run: its toolchain or dependencies are not installed",
	}
	for blocker, want := range cases {
		run := domain.NewRun("r1", domain.PrePush, domain.ResolvedPolicy{}, "main")
		err := run.RecordStep(domain.StepResult{
			Step:    domain.StepLint,
			Status:  domain.StepFail,
			Blocker: blocker,
		})
		if err != nil {
			t.Fatal(err)
		}
		if run.Message() != want {
			t.Errorf("blocker %q: message = %q, want %q", blocker, run.Message(), want)
		}
		if run.Blocker() != blocker {
			t.Errorf("blocker %q not carried onto the run (got %q)", blocker, run.Blocker())
		}
	}
}

// An advisory step's report is printed at pre-commit when another step
// failed too (vee finding 3).
func TestPreCommitExit_PrintsAdvisoriesBesideAFailure(t *testing.T) {
	var out, errb bytes.Buffer
	res := application.RunResult{
		Outcome:    domain.OutcomeFailed,
		Message:    "step lint failed",
		Policy:     domain.ResolvedPolicy{Steps: []domain.StepName{"lint", "review"}},
		Advisories: map[domain.StepName]string{"review": "review: exit 1, advisory\n  | a.go:3"},
	}
	runPreCommitExit(stubPreCommitReporter{}, res, &out, &errb)
	if !strings.Contains(out.String()+errb.String(), "review: exit 1, advisory\n  | a.go:3") {
		t.Errorf("advisory report not printed beside the failure:\nstdout %q\nstderr %q", out.String(), errb.String())
	}
}

type failingFixReporter struct{ stubPreCommitReporter }

func (failingFixReporter) ApplyFixPatch(string) error { return errors.New("patch does not apply") }

// …and when re-applying the fixes fails (vee finding 3).
func TestPreCommitExit_PrintsAdvisoriesWhenTheFixFails(t *testing.T) {
	var out, errb bytes.Buffer
	res := application.RunResult{
		Outcome:    domain.OutcomePassed,
		FixPatch:   "PATCH",
		Policy:     domain.ResolvedPolicy{Steps: []domain.StepName{"review"}},
		Advisories: map[domain.StepName]string{"review": "review: exit 0, advisory"},
	}
	runPreCommitExit(failingFixReporter{}, res, &out, &errb)
	if !strings.Contains(out.String()+errb.String(), "review: exit 0, advisory") {
		t.Errorf("advisory report lost on the patch path:\nstdout %q\nstderr %q", out.String(), errb.String())
	}
}

// After #535 and #536 both reach runPreCommitExit: the advisory report and
// the run's warnings are printed before every exit — beside a failure and
// when re-applying the fixes fails.
func TestPreCommitExit_AdvisoriesAndWarningsBeforeEveryExit(t *testing.T) {
	for _, tc := range []struct {
		name     string
		reporter preCommitReporter
		outcome  domain.Outcome
		patch    string
	}{
		{"a failing step", stubPreCommitReporter{}, domain.OutcomeFailed, ""},
		{"the fixes do not apply", failingFixReporter{}, domain.OutcomePassed, "PATCH"},
		{"a pass", stubPreCommitReporter{}, domain.OutcomePassed, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			res := application.RunResult{
				Outcome:    tc.outcome,
				Message:    "step lint failed",
				FixPatch:   tc.patch,
				Policy:     domain.ResolvedPolicy{Steps: []domain.StepName{"lint", "review"}},
				Advisories: map[domain.StepName]string{"review": "review: exit 1, advisory"},
				Warnings:   []string{"steps lint, test ran in parallel in one worktree and changed a.go"},
			}
			runPreCommitExit(tc.reporter, res, &out, &errb)
			all := out.String() + errb.String()
			for _, want := range []string{"review: exit 1, advisory", "ran in parallel in one worktree"} {
				if !strings.Contains(all, want) {
					t.Errorf("%q not printed:\nstdout %q\nstderr %q", want, out.String(), errb.String())
				}
			}
		})
	}
}

// #531: beside a failure, each failed step's full log is named, in both hooks.
func TestFailureLogs_PrintedBesideTheFailure(t *testing.T) {
	res := application.RunResult{
		Outcome:     domain.OutcomeFailed,
		Message:     "step linux-test failed (killed by SIGKILL)",
		Policy:      domain.ResolvedPolicy{Steps: []domain.StepName{"lint", "linux-test"}},
		FailureLogs: map[domain.StepName]string{"linux-test": "/repo/.git/warden/step-logs/run_1/linux-test.log"},
	}
	const want = "warden: full output of linux-test: /repo/.git/warden/step-logs/run_1/linux-test.log"
	var out, errb bytes.Buffer
	runPreCommitExit(stubPreCommitReporter{}, res, &out, &errb)
	if !strings.Contains(errb.String(), want) {
		t.Errorf("pre-commit stderr = %q", errb.String())
	}
	res.Hook = domain.PrePush
	var push bytes.Buffer
	runPrePushExit(res, &push)
	if !strings.Contains(push.String(), want) || !strings.Contains(push.String(), "killed by SIGKILL") {
		t.Errorf("pre-push output = %q", push.String())
	}
}

// #531 F: the interactive pre-push path names the logs too, after the TUI.
func TestReportAfterTUI_NamesTheFailureLogs(t *testing.T) {
	res := application.RunResult{
		Outcome:     domain.OutcomeFailed,
		Hook:        domain.PrePush,
		Policy:      domain.ResolvedPolicy{Steps: []domain.StepName{"lint", "test"}},
		FailureLogs: map[domain.StepName]string{"lint": "/l/lint.log", "test": "/l/test.log"},
	}
	var out bytes.Buffer
	reportAfterTUI(&out, res)
	for _, want := range []string{"warden: full output of lint: /l/lint.log", "warden: full output of test: /l/test.log"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q:\n%s", want, out.String())
		}
	}
}
