package steps

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// #531: a failed step keeps how it ended and its whole output, so a killed
// container cannot read as a failing test.
func TestShellStep_FailureKeepsHowItEndedAndTheWholeOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("commands assume a POSIX shell")
	}
	long := strings.Repeat("x", 9000)
	run := func(t *testing.T, command string) (domain.StepResult, string) {
		t.Helper()
		logs := filepath.Join(t.TempDir(), "step-logs", "run_1")
		res, err := NewShellStep("linux-test", "linux-test").Run(context.Background(), application.StepContext{
			WorktreeDir:   t.TempDir(),
			Commands:      map[string]string{"linux-test": command},
			FailureLogDir: logs,
		})
		if err != nil {
			t.Fatal(err)
		}
		return res, logs
	}
	readLog := func(t *testing.T, res domain.StepResult, logs string) string {
		t.Helper()
		if res.LogPath != filepath.Join(logs, "linux-test.log") {
			t.Fatalf("log path = %q", res.LogPath)
		}
		b, err := os.ReadFile(res.LogPath)
		if err != nil {
			t.Fatal(err)
		}
		for path, want := range map[string]os.FileMode{res.LogPath: 0o600, logs: 0o700} {
			if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != want {
				t.Errorf("%s: mode %v, want %v (err %v)", path, fi.Mode().Perm(), want, err)
			}
		}
		return string(b)
	}

	t.Run("killed mid-output: the signal is named and the log is whole", func(t *testing.T) {
		res, logs := run(t, "echo '"+long+"'; printf 'test decoding ...'; kill -9 $$")
		if res.Status != domain.StepFail || res.Signal != "SIGKILL" {
			t.Fatalf("status %s, signal %q", res.Status, res.Signal)
		}
		if out := readLog(t, res, logs); !strings.Contains(out, long) || !strings.HasSuffix(out, "test decoding ...") {
			t.Errorf("the log is not the whole output (%d bytes)", len(out))
		}
	})
	t.Run("exit 1: the status and the same log", func(t *testing.T) {
		res, logs := run(t, "echo 'FAIL: TestX'; exit 1")
		if res.ExitCode != 1 || res.Signal != "" || res.EndDescription() != "exit 1" {
			t.Fatalf("exit %d, signal %q, end %q", res.ExitCode, res.Signal, res.EndDescription())
		}
		if out := readLog(t, res, logs); out != "FAIL: TestX\n" {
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
		res, logs := run(t, "echo fine")
		if res.Status != domain.StepPass || res.LogPath != "" {
			t.Fatalf("status %s, log %q", res.Status, res.LogPath)
		}
		if _, err := os.Stat(logs); !os.IsNotExist(err) {
			t.Errorf("a passing run made the log directory: %v", err)
		}
	})
	t.Run("without a log directory nothing is written", func(t *testing.T) {
		res, err := NewShellStep("linux-test", "linux-test").Run(context.Background(), application.StepContext{
			WorktreeDir: t.TempDir(),
			Commands:    map[string]string{"linux-test": "exit 1"},
		})
		if err != nil || res.LogPath != "" || res.ExitCode != 1 {
			t.Fatalf("err %v, log %q, exit %d", err, res.LogPath, res.ExitCode)
		}
	})
}

// Logs are pruned: a clone keeps the newest runs' logs, and always the
// current run's.
func TestWriteFailureLog_PrunesOldRuns(t *testing.T) {
	root := t.TempDir()
	base := time.Now().Add(-time.Hour)
	for i := 0; i < keptFailureRuns+5; i++ {
		dir := filepath.Join(root, "run_old"+strings.Repeat("x", i))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		mod := base.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(dir, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := writeFailureLog(filepath.Join(root, "run_now"), "test", []byte("out")); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(root)
	if len(entries) != keptFailureRuns {
		t.Errorf("%d run directories kept, want %d", len(entries), keptFailureRuns)
	}
	if _, err := os.Stat(filepath.Join(root, "run_now", "test.log")); err != nil {
		t.Errorf("the current run's log was pruned: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "run_old")); !os.IsNotExist(err) {
		t.Errorf("the oldest run survived: %v", err)
	}
	if _, err := writeFailureLog(filepath.Join(root, "run_now"), "../escape", []byte("x")); err == nil {
		t.Error("a step name with a path separator was written")
	}
}
