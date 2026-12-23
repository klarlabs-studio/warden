package steps

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// recordingSink keeps logs in memory, as the run's sink would on disk.
type recordingSink struct {
	logs map[domain.StepName]string
	err  error
}

func (r *recordingSink) Keep(step domain.StepName, out []byte) (string, error) {
	if r.err != nil {
		return "", r.err
	}
	if r.logs == nil {
		r.logs = map[domain.StepName]string{}
	}
	r.logs[step] = string(out)
	return "/logs/" + string(step) + ".log", nil
}

// #531: a failed step keeps how it ended and its whole output, so a killed
// container cannot read as a failing test.
func TestShellStep_FailureKeepsHowItEndedAndTheWholeOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("commands assume a POSIX shell")
	}
	long := strings.Repeat("x", 9000)
	run := func(t *testing.T, command string) (domain.StepResult, *recordingSink) {
		t.Helper()
		sink := &recordingSink{}
		res, err := NewShellStep("linux-test", "linux-test").Run(context.Background(), application.StepContext{
			WorktreeDir: t.TempDir(),
			Commands:    map[string]string{"linux-test": command},
			FailureLogs: sink,
		})
		if err != nil {
			t.Fatal(err)
		}
		return res, sink
	}

	t.Run("killed mid-output: the signal is named and the log is whole", func(t *testing.T) {
		res, sink := run(t, "echo '"+long+"'; printf 'test decoding ...'; kill -9 $$")
		if res.Status != domain.StepFail || res.Signal != "SIGKILL" || res.LogPath != "/logs/linux-test.log" {
			t.Fatalf("status %s, signal %q, log %q", res.Status, res.Signal, res.LogPath)
		}
		if out := sink.logs["linux-test"]; !strings.Contains(out, long) || !strings.HasSuffix(out, "test decoding ...") {
			t.Errorf("the log is not the whole output (%d bytes)", len(out))
		}
	})
	t.Run("exit 1: the status and the same log", func(t *testing.T) {
		res, sink := run(t, "echo 'FAIL: TestX'; exit 1")
		if res.ExitCode != 1 || res.Signal != "" || res.EndDescription() != "exit 1" {
			t.Fatalf("exit %d, signal %q, end %q", res.ExitCode, res.Signal, res.EndDescription())
		}
		if out := sink.logs["linux-test"]; out != "FAIL: TestX\n" {
			t.Errorf("log = %q", out)
		}
	})
	t.Run("silence before the end is measured", func(t *testing.T) {
		res, _ := run(t, "echo started; sleep 1.3; exit 3")
		if res.QuietFor < time.Second || res.QuietFor > 10*time.Second {
			t.Errorf("quiet for %v, want about 1.3s", res.QuietFor)
		}
	})
	t.Run("a pass keeps no log", func(t *testing.T) {
		res, sink := run(t, "echo fine")
		if res.Status != domain.StepPass || res.LogPath != "" || len(sink.logs) != 0 {
			t.Fatalf("status %s, log %q, kept %v", res.Status, res.LogPath, sink.logs)
		}
	})
	t.Run("without a sink nothing is kept", func(t *testing.T) {
		res, err := NewShellStep("linux-test", "linux-test").Run(context.Background(), application.StepContext{
			WorktreeDir: t.TempDir(),
			Commands:    map[string]string{"linux-test": "exit 1"},
		})
		if err != nil || res.LogPath != "" || res.ExitCode != 1 {
			t.Fatalf("err %v, log %q, exit %d", err, res.LogPath, res.ExitCode)
		}
	})
	t.Run("a refusal is said once, the verdict is untouched", func(t *testing.T) {
		var said []string
		for _, sinkErr := range []error{errors.New("warden/step-logs is a symbolic link"), application.ErrFailureLogNotKept} {
			res, err := NewShellStep("linux-test", "linux-test").Run(context.Background(), application.StepContext{
				WorktreeDir: t.TempDir(),
				Commands:    map[string]string{"linux-test": "exit 1"},
				FailureLogs: &recordingSink{err: sinkErr},
				OnOutput:    func(l string) { said = append(said, l) },
			})
			if err != nil || res.Status != domain.StepFail || res.LogPath != "" {
				t.Fatalf("err %v, status %s, log %q", err, res.Status, res.LogPath)
			}
		}
		var notes int
		for _, l := range said {
			if strings.Contains(l, "could not keep") {
				notes++
			}
		}
		if notes != 1 {
			t.Errorf("the refusal was said %d times: %q", notes, said)
		}
	})
}

// #531 C: a step that fails only on warden's own check of its container's
// bounds keeps its log too: the log is decided after the final result.
func TestShellStep_ShortfallFailureKeepsItsLog(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	fakeContainerEngine(t, dir, "docker", "0", testImageJSON)
	selected, err := ResolveContainer(domain.ExecutionConfig{Runtime: "docker", Image: "checks:dev", Limits: &domain.ExecutionLimits{Memory: "512MiB", CPUs: "1.5", Pids: 128}})
	if err != nil {
		t.Fatal(err)
	}
	selected.RequireObservedBounds = true
	t.Setenv("WARDEN_TEST_OBSERVED", "")
	sink := &recordingSink{}
	sc := application.StepContext{WorktreeDir: t.TempDir(), Hook: domain.PrePush, Container: selected, Commands: map[string]string{"test": "true"}, FailureLogs: sink}
	res, err := NewShellStep(domain.StepTest, "test").Run(context.Background(), sc)
	if err != nil || res.Status != domain.StepFail {
		t.Fatalf("result=%+v err=%v", res, err)
	}
	if res.LogPath == "" || len(sink.logs) != 1 {
		t.Errorf("a shortfall failure kept no log: path %q, kept %v", res.LogPath, sink.logs)
	}
}

// #531 E: with no separate stdout asked for, both streams share one writer,
// so the command gets one pipe and its output keeps the order it wrote it in.
func TestWireOutput_OneStreamIsOnePipe(t *testing.T) {
	for _, tc := range []struct {
		name string
		sc   application.StepContext
	}{
		{"stamped only", application.StepContext{LastOutput: new(atomic.Int64)}},
		{"streamed", application.StepContext{LastOutput: new(atomic.Int64), OnOutput: func(string) {}}},
	} {
		cmd := exec.Command("true")
		var buf bytes.Buffer
		wireOutput(cmd, tc.sc, &buf, nil, nil)()
		if cmd.Stdout != cmd.Stderr {
			t.Errorf("%s: stdout and stderr have separate writers, so separate pipes", tc.name)
		}
	}
	if runtime.GOOS == "windows" {
		return
	}
	var lines []string
	sc := application.StepContext{LastOutput: new(atomic.Int64), OnOutput: func(l string) { lines = append(lines, l) }}
	script := "i=0; while [ $i -lt 200 ]; do echo out$i; echo err$i >&2; i=$((i+1)); done"
	out, err := runCaptured(exec.Command("sh", "-c", script), sc)
	if err != nil {
		t.Fatal(err)
	}
	var want strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&want, "out%d\nerr%d\n", i, i)
	}
	if string(out) != want.String() {
		t.Error("stdout and stderr came back out of order")
	}
	if strings.Join(lines, "\n")+"\n" != want.String() {
		t.Error("the streamed lines came out of order")
	}
}
