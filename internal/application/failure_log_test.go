package application

import (
	"context"
	"errors"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

type fakeStepLogs struct {
	gitDir, run string
	err         error
	sink        *fakeSink
}

func (f *fakeStepLogs) ForRun(gitDir string, id domain.RunID) (FailureLogSink, error) {
	f.gitDir, f.run = gitDir, string(id)
	if f.err != nil {
		return nil, f.err
	}
	f.sink = &fakeSink{}
	return f.sink, nil
}

type fakeSink struct{ closed bool }

func (*fakeSink) Keep(step domain.StepName, _ []byte) (string, error) {
	return "/logs/" + string(step) + ".log", nil
}

func (s *fakeSink) Close() error { s.closed = true; return nil }

// #531: a local run's steps get the run's sink under the clone's git dir, and
// a failed step's log path and how it ended reach the result. Under
// --attest-only (CI, a shared box) no log is kept.
func TestRunner_FailureLogs(t *testing.T) {
	for _, attestOnly := range []bool{false, true} {
		gitDir := t.TempDir()
		git := &fakeGit{gitDir: gitDir, root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
		kernel := &fakeKernel{results: map[domain.StepName]domain.StepResult{
			domain.StepTest: {Step: domain.StepTest, Status: domain.StepFail, ExitCode: 137, LogPath: "/logs/test.log"},
		}}
		r := newRunner(t, git, kernel, fakeApprover{approve: true}, prePushCfg())
		r.Settings.AttestOnly = attestOnly
		store := &fakeStepLogs{}
		r.StepLogs = store
		var sc StepContext
		r.Kernels = &contextFactory{kernel: kernel, sc: &sc}
		res, err := r.Run(context.Background(), domain.PrePush)
		if err != nil {
			t.Fatal(err)
		}
		if attestOnly {
			if sc.FailureLogs != nil || store.run != "" {
				t.Errorf("--attest-only: steps got a log sink")
			}
			continue
		}
		if sc.FailureLogs == nil || store.gitDir != gitDir || store.run != res.RunID {
			t.Errorf("sink for %q/%q, want %q/%q", store.gitDir, store.run, gitDir, res.RunID)
		}
		if store.sink == nil || !store.sink.closed {
			t.Error("the run's logs were not closed when its steps were over")
		}
		if res.FailureLogs[domain.StepTest] != "/logs/test.log" {
			t.Errorf("failure logs = %v", res.FailureLogs)
		}
		if !strings.Contains(res.Message, "step test failed (exit 137:") {
			t.Errorf("message = %q", res.Message)
		}
	}
}

// #531 D: every failed step of a parallel batch names its log, not only the
// one that ended the run.
func TestRunner_FailureLogsOfAWholeBatch(t *testing.T) {
	git := &fakeGit{gitDir: t.TempDir(), root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel := &fakeKernel{results: map[domain.StepName]domain.StepResult{
		domain.StepLint: {Step: domain.StepLint, Status: domain.StepFail, ExitCode: 1, LogPath: "/logs/lint.log"},
		domain.StepTest: {Step: domain.StepTest, Status: domain.StepFail, ExitCode: 1, LogPath: "/logs/test.log"},
		"audit":         {Step: "audit", Status: domain.StepFail, ExitCode: 1, LogError: "disk full"},
	}}
	cfg := prePushCfg()
	cfg.Steps["pre_push"] = []domain.StepName{domain.StepLint, domain.StepTest, "audit"}
	res, err := newRunner(t, git, kernel, fakeApprover{approve: true}, cfg).Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.FailureLogs) != 2 || res.FailureLogs[domain.StepTest] != "/logs/test.log" || res.FailureLogs[domain.StepLint] != "/logs/lint.log" {
		t.Errorf("failure logs = %v, want both steps", res.FailureLogs)
	}
	if !strings.Contains(strings.Join(res.Warnings, "\n"), "could not keep audit's full output: disk full") {
		t.Errorf("a later failure's lost log is not said: %v", res.Warnings)
	}
}

// #531 b5: logs that cannot be set up are said as a run warning, so a run
// without a live view says it too, and the run goes on.
func TestRunner_FailureLogsThatCannotBeKeptAreAWarning(t *testing.T) {
	git := &fakeGit{gitDir: t.TempDir(), root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel := &fakeKernel{results: map[domain.StepName]domain.StepResult{
		domain.StepTest: {Step: domain.StepTest, Status: domain.StepFail, ExitCode: 1, LogError: "disk full"},
	}}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, prePushCfg())
	r.StepLogs = &fakeStepLogs{err: errors.New("warden/step-logs is a symbolic link")}
	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil || res.Outcome != domain.OutcomeFailed {
		t.Fatalf("outcome %s, err %v", res.Outcome, err)
	}
	all := strings.Join(res.Warnings, "\n")
	for _, want := range []string{"will not be kept for this run: warden/step-logs is a symbolic link", "could not keep test's full output: disk full"} {
		if !strings.Contains(all, want) {
			t.Errorf("warnings lack %q: %v", want, res.Warnings)
		}
	}
}
