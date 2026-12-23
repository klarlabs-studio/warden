package domain

import (
	"testing"
	"time"
)

// #531: how a failed step ended is kept and named, so a killed container
// cannot read as a failing test.
func TestStepResult_EndDescription(t *testing.T) {
	for _, tc := range []struct {
		name string
		res  StepResult
		want string
	}{
		{"an ordinary failure", StepResult{Status: StepFail, ExitCode: 1}, "exit 1"},
		{"killed by a signal", StepResult{Status: StepFail, Signal: "SIGKILL"}, "killed by SIGKILL"},
		{"a shell reporting a SIGKILL", StepResult{Status: StepFail, ExitCode: 137}, "exit 137: what a shell reports for a process killed by SIGKILL, often out of memory"},
		{"a shell reporting a SIGTERM", StepResult{Status: StepFail, ExitCode: 143}, "exit 143: what a shell reports for a process ended by SIGTERM"},
		{"not found", StepResult{Status: StepFail, ExitCode: 127}, "exit 127: command not found"},
		{"not executable", StepResult{Status: StepFail, ExitCode: 126}, "exit 126: command not executable"},
		{"a docker error is not guessed at", StepResult{Status: StepFail, ExitCode: 125}, "exit 125"},
		{"no status", StepResult{Status: StepFail}, ""},
		{"a pass", StepResult{Status: StepPass}, ""},
		{"quiet before the end", StepResult{Status: StepFail, Signal: "SIGKILL", QuietFor: 4*time.Minute + 1500*time.Millisecond}, "killed by SIGKILL; no output for the last 4m1s"},
		{"a short pause is not worth saying", StepResult{Status: StepFail, ExitCode: 1, QuietFor: 400 * time.Millisecond}, "exit 1"},
	} {
		if got := tc.res.EndDescription(); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestRun_FailureMessageSaysHowTheStepEnded(t *testing.T) {
	run := NewRun("run_1", PrePush, ResolvedPolicy{Steps: []StepName{"linux-test"}}, "main")
	_ = run.RecordStep(StepResult{Step: "linux-test", Status: StepFail, ExitCode: 137})
	if got, want := run.Message(), "step linux-test failed (exit 137: what a shell reports for a process killed by SIGKILL, often out of memory)"; got != want {
		t.Errorf("message = %q, want %q", got, want)
	}
	plain := NewRun("run_2", PrePush, ResolvedPolicy{Steps: []StepName{"lint"}}, "main")
	_ = plain.RecordStep(StepResult{Step: "lint", Status: StepFail})
	if got := plain.Message(); got != "step lint failed" {
		t.Errorf("a failure without a status = %q", got)
	}
}

func TestRun_FailureLogs(t *testing.T) {
	run := NewRun("run_1", PrePush, ResolvedPolicy{Steps: []StepName{"lint", "test"}}, "main")
	_ = run.RecordStep(StepResult{Step: "lint", Status: StepPass})
	_ = run.RecordStep(StepResult{Step: "test", Status: StepFail, ExitCode: 1, LogPath: "/x/test.log"})
	if got := run.FailureLogs(); len(got) != 1 || got["test"] != "/x/test.log" {
		t.Errorf("failure logs = %v", got)
	}
}
