package application

import (
	"context"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

type fakeStepLogs struct{ gitDir, run string }

func (f *fakeStepLogs) ForRun(gitDir string, id domain.RunID) FailureLogSink {
	f.gitDir, f.run = gitDir, string(id)
	return fakeSink{}
}

type fakeSink struct{}

func (fakeSink) Keep(step domain.StepName, _ []byte) (string, error) {
	return "/logs/" + string(step) + ".log", nil
}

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
	}}
	cfg := prePushCfg()
	cfg.Steps["pre_push"] = []domain.StepName{domain.StepLint, domain.StepTest}
	res, err := newRunner(t, git, kernel, fakeApprover{approve: true}, cfg).Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.FailureLogs) != 2 || res.FailureLogs[domain.StepTest] != "/logs/test.log" || res.FailureLogs[domain.StepLint] != "/logs/lint.log" {
		t.Errorf("failure logs = %v, want both steps", res.FailureLogs)
	}
}
