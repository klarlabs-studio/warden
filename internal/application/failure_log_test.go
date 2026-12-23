package application

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// #531: steps get the run's own log directory under the clone's warden state,
// and a failed step's log path and how it ended reach the result.
func TestRunner_FailureLogDirAndPath(t *testing.T) {
	gitDir := t.TempDir()
	git := &fakeGit{gitDir: gitDir, root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel := &fakeKernel{results: map[domain.StepName]domain.StepResult{
		domain.StepTest: {Step: domain.StepTest, Status: domain.StepFail, ExitCode: 137, LogPath: "/logs/test.log"},
	}}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, prePushCfg())
	var sc StepContext
	r.Kernels = &contextFactory{kernel: kernel, sc: &sc}
	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(gitDir, "warden", "step-logs", res.RunID)
	if sc.FailureLogDir != want {
		t.Errorf("steps got FailureLogDir %q, want %q", sc.FailureLogDir, want)
	}
	if res.FailureLogs[domain.StepTest] != "/logs/test.log" {
		t.Errorf("failure logs = %v", res.FailureLogs)
	}
	if !strings.Contains(res.Message, "step test failed (exit 137:") {
		t.Errorf("message = %q", res.Message)
	}
}
