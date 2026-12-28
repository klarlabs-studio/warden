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

// What golangci-lint 2.12.2 and 2.16.0 print, and nothing else, when another
// copy holds the lock.
const linterRefusal = "Error: parallel golangci-lint is running\n" +
	"The command is terminated due to an error: parallel golangci-lint is running\n"

// The shape of a cargo test run that waited for a lock and then ran.
const cargoWaited = "    Blocking waiting for file lock on package cache\n" +
	"    Blocking waiting for file lock on build directory\n"
const cargoFailures = "   Compiling c v0.1.0 (/w/c)\n" +
	"    Finished `test` profile [unoptimized + debuginfo] target(s) in 1.20s\n" +
	"     Running unittests src/lib.rs (target/debug/deps/c-1)\n\nrunning 3 tests\n" +
	"test good ... ok\ntest bad ... FAILED\ntest worse ... FAILED\n\nfailures:\n    bad\n    worse\n\n" +
	"test result: FAILED. 1 passed; 2 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.01s\n\n" +
	"error: test failed, to rerun pass `--lib`\n"

func TestIsContention(t *testing.T) {
	contending := []string{
		"Error: parallel golangci-lint is running",
		"ERROR: PARALLEL GOLANGCI-LINT IS RUNNING", // matched case-insensitively
		linterRefusal,
		strings.ReplaceAll(linterRefusal, "\n", "\r\n"),
		linterRefusal + "make: *** [lint] Error 3\n", // a task runner adds its own line
		"lint-1  | " + linterRefusal,                 // or a prefix
	}
	for _, out := range contending {
		if !isContention(out) {
			t.Errorf("isContention(%q) = false, want true", out)
		}
	}

	// A real finding must never be mistaken for contention — that would retry a
	// genuine failure and then soften it into "could not run".
	notContending := []string{
		"",
		"main.go:12:2: undefined: foo",
		"FAIL\tgo.klarlabs.de/warden/internal/cli\t0.4s",
		"level=error msg=\"running is required\"",
		"lock the mutex before reading the map", // a lint message *about* locks
		// Printed while working, not instead of it.
		cargoWaited,
		cargoWaited + cargoFailures,
		"thread 'main' panicked: failed to spawn thread: Resource temporarily unavailable (os error 11)",
		// No single tool's refusal: a test of a lock prints these as well.
		"--- FAIL: TestLock\n    lock_test.go:9: could not acquire lock on /tmp/x",
		"unable to acquire lock, trying again",
		"another instance is already running",
		// The refusal quoted by something that did run.
		"    a_test.go:9: got \"Error: parallel golangci-lint is running\", want none",
	}
	for _, out := range notContending {
		if isContention(out) {
			t.Errorf("isContention(%q) = true, want false", out)
		}
	}
}

// #597: cargo says that it waits for a lock and then runs. The step is judged by
// what the command found: once, as a failure, with the command's exit code.
func TestShellStep_AFailureAfterAWaitIsAFailure(t *testing.T) {
	dir := t.TempDir()
	runs := filepath.Join(dir, "runs")
	log := filepath.Join(dir, "log")
	if err := os.WriteFile(log, []byte(cargoWaited+cargoFailures), 0o600); err != nil {
		t.Fatal(err)
	}
	// A second attempt would pass, as a flaky test can.
	script := `echo run >> ` + runs + `; [ "$(grep -c run ` + runs + `)" = 1 ] || exit 0; cat ` + log + `; exit 101`
	sc := application.StepContext{WorktreeDir: dir, Commands: map[string]string{"test": script}}
	res, err := NewShellStep(domain.StepTest, "test").Run(context.Background(), sc)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != domain.StepFail || res.Blocker != domain.BlockerNone || res.Summary != "test failed" {
		t.Fatalf("status %s, blocker %q, summary %q; want an ordinary failure", res.Status, res.Blocker, res.Summary)
	}
	if res.ExitCode != 101 || !res.CommandVerdict {
		t.Errorf("exit %d, command verdict %v; want 101 and the command's own verdict", res.ExitCode, res.CommandVerdict)
	}
	if msg := res.Findings[0].Message; !strings.Contains(msg, "2 failed") || strings.Contains(msg, "Nothing is wrong") {
		t.Errorf("message must be the test results: %q", msg)
	}
	if b, _ := os.ReadFile(runs); strings.Count(string(b), "run") != 1 {
		t.Errorf("the command ran %d times, want once", strings.Count(string(b), "run"))
	}
}

// Killed while it waited, cargo has printed nothing but the waiting line. That
// says neither that the lock was the end of it nor what the check would have
// found: the step names the signal and shows the line, and is not run again.
func TestShellStep_KilledWhileWaitingNamesTheSignal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no signals")
	}
	sc := application.StepContext{
		WorktreeDir: t.TempDir(),
		Commands:    map[string]string{"test": `echo "    Blocking waiting for file lock on build directory"; kill -TERM $$; sleep 5`},
	}
	res, err := NewShellStep(domain.StepTest, "test").Run(context.Background(), sc)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != domain.StepFail || res.Blocker != domain.BlockerNone {
		t.Fatalf("status %s, blocker %q; want a failure", res.Status, res.Blocker)
	}
	if got := res.EndDescription(); got != "killed by SIGTERM" {
		t.Errorf("EndDescription = %q, want the signal", got)
	}
	if !strings.Contains(res.Findings[0].Message, "waiting for file lock") {
		t.Errorf("the waiting line must be shown: %q", res.Findings[0].Message)
	}
}

// A tool that declines to start because a sibling holds its lock has not
// answered "is this tree clean". Warden must wait it out rather than report a
// lint error that does not exist.
func TestShellStep_RetriesThroughLockContention(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "lock-released")

	// Refuse exactly like golangci-lint does until the marker appears; the second
	// attempt finds it and succeeds.
	script := `if [ ! -f ` + marker + ` ]; then
  touch ` + marker + `
  echo "Error: parallel golangci-lint is running" >&2
  exit 1
fi
exit 0`

	var lines []string
	sc := application.StepContext{
		WorktreeDir: dir,
		Commands:    map[string]string{"lint": script},
		OnOutput:    func(l string) { lines = append(lines, l) },
	}

	start := time.Now()
	res, err := NewShellStep(domain.StepLint, "lint").Run(context.Background(), sc)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != domain.StepPass {
		t.Fatalf("status = %s (%s), want pass after the lock cleared", res.Status, res.Summary)
	}
	// It really waited rather than passing by accident on the first attempt.
	if elapsed := time.Since(start); elapsed < contentionPoll {
		t.Errorf("returned in %s, expected at least one %s poll", elapsed, contentionPoll)
	}
	if !strings.Contains(strings.Join(lines, "\n"), "holds lint's lock, waiting") {
		t.Errorf("developer was not told why the step paused: %q", lines)
	}
}

// The notice must be emitted once, not on every poll — a wall of identical
// lines is its own kind of noise.
func TestShellStep_ContentionNoticeIsEmittedOnce(t *testing.T) {
	dir := t.TempDir()
	counter := filepath.Join(dir, "n")
	script := `n=$(cat ` + counter + ` 2>/dev/null || echo 0)
n=$((n+1)); echo $n > ` + counter + `
if [ "$n" -lt 3 ]; then echo "Error: parallel golangci-lint is running" >&2; exit 1; fi
exit 0`

	var notices int
	sc := application.StepContext{
		WorktreeDir: dir,
		Commands:    map[string]string{"lint": script},
		OnOutput: func(l string) {
			if strings.Contains(l, "waiting…") {
				notices++
			}
		},
	}
	res, err := NewShellStep(domain.StepLint, "lint").Run(context.Background(), sc)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != domain.StepPass {
		t.Fatalf("status = %s (%s), want pass", res.Status, res.Summary)
	}
	if notices != 1 {
		t.Errorf("emitted %d waiting notices across 2 retries, want exactly 1", notices)
	}
}

// A genuine failure must fail immediately and keep saying "failed" — the
// contention path must never launder a real lint error into "could not run".
func TestShellStep_RealFailureIsNotTreatedAsContention(t *testing.T) {
	dir := t.TempDir()
	sc := application.StepContext{
		WorktreeDir: dir,
		Commands:    map[string]string{"lint": `echo "main.go:1:1: undefined: foo"; exit 1`},
	}
	start := time.Now()
	res, err := NewShellStep(domain.StepLint, "lint").Run(context.Background(), sc)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != domain.StepFail {
		t.Fatalf("status = %s, want fail", res.Status)
	}
	if res.Summary != "lint failed" {
		t.Errorf("Summary = %q, want the ordinary failure wording", res.Summary)
	}
	if elapsed := time.Since(start); elapsed >= contentionPoll {
		t.Errorf("a real failure waited %s — it must not be retried", elapsed)
	}
	if len(res.Findings) != 1 || !strings.Contains(res.Findings[0].Message, "undefined: foo") {
		t.Errorf("the tool's own output must survive: %+v", res.Findings)
	}
}

// Exhausting the budget still fails the gate — "I could not check" is not "the
// tree is clean" — but the wording must point at the lock, not at the code.
func TestShellStep_PersistentContentionFailsHonestly(t *testing.T) {
	// Shrink the budget so the test does not wait a real minute.
	origBudget, origPoll := contentionBudget, contentionPoll
	contentionBudget, contentionPoll = 50*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { contentionBudget, contentionPoll = origBudget, origPoll })

	sc := application.StepContext{
		WorktreeDir: t.TempDir(),
		Commands:    map[string]string{"lint": `echo "Error: parallel golangci-lint is running" >&2; exit 1`},
	}
	res, err := NewShellStep(domain.StepLint, "lint").Run(context.Background(), sc)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != domain.StepFail {
		t.Fatalf("status = %s, want fail — an unverified tree must not pass", res.Status)
	}
	if !strings.Contains(res.Summary, "could not run") {
		t.Errorf("Summary = %q, want it to name contention rather than a lint error", res.Summary)
	}
	msg := res.Findings[0].Message
	if !strings.Contains(msg, "Nothing is wrong with your tree") {
		t.Errorf("message must not send the reader hunting a nonexistent lint error: %q", msg)
	}
}

// A cancelled run must surface as cancellation, not as contention.
func TestShellStep_CancellationBeatsContention(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sc := application.StepContext{
		WorktreeDir: t.TempDir(),
		Commands:    map[string]string{"lint": `echo "Error: parallel golangci-lint is running" >&2; exit 1`},
	}
	res, err := NewShellStep(domain.StepLint, "lint").Run(ctx, sc)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != domain.StepFail {
		t.Fatalf("status = %s, want fail", res.Status)
	}
	if strings.Contains(res.Summary, "could not run") {
		t.Errorf("a cancelled run must not be reported as lock contention: %q", res.Summary)
	}
}

// Review of ADR 0019: a step whose own budget ends while it waits out another
// process's lock was stopped by that budget, though the command it last ran
// failed for the lock: it is marked and said to time out.
func TestShellStep_BudgetEndingInAContentionWaitIsATimeout(t *testing.T) {
	const budget = 300 * time.Millisecond // shorter than one contention poll
	ctx, deadline := budgetContext(t, budget)
	sc := application.StepContext{
		WorktreeDir: t.TempDir(),
		Commands:    map[string]string{"lint": `echo "Error: parallel golangci-lint is running" >&2; exit 1`},
		Timeout:     budget,
		Budget:      deadline,
	}
	res, err := NewShellStep(domain.StepLint, "lint").Run(ctx, sc)
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut || !strings.Contains(res.Findings[0].Message, "timed out") {
		t.Errorf("a budget that ended in the lock wait: TimedOut=%v %q", res.TimedOut, res.Findings[0].Message)
	}
}
