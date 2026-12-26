package steps

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

type scriptedStep struct {
	res domain.StepResult
	err error
}

func (s scriptedStep) Name() domain.StepName { return domain.StepReview }
func (s scriptedStep) Run(context.Context, application.StepContext) (domain.StepResult, error) {
	return s.res, s.err
}

func TestAdvisoryStep(t *testing.T) {
	failing := domain.StepResult{
		Step: domain.StepReview, Status: domain.StepFail, Blocker: domain.BlockerEnvironment, CommandVerdict: true,
		Summary:  "review could not run (missing toolchain)",
		Findings: []domain.Finding{{Severity: domain.SeverityHigh, Message: "a.go:3 unchecked error"}},
	}
	exited := domain.StepResult{
		Step: domain.StepReview, Status: domain.StepFail, Summary: "review failed", ExitCode: 1, CommandVerdict: true,
		Findings: []domain.Finding{{Severity: domain.SeverityHigh, Message: "unchecked error"}},
	}
	timedOut := domain.StepResult{
		Step: domain.StepReview, Status: domain.StepFail, Summary: "review timed out", CommandVerdict: true, TimedOut: true,
		Findings: []domain.Finding{{Severity: domain.SeverityHigh, Message: "review timed out after 1s", Rule: "step/timeout"}},
	}
	// A tool's own report that only names the rule is not warden's kill.
	ruleOnly := domain.StepResult{
		Step: domain.StepReview, Status: domain.StepFail, Summary: "review failed", CommandVerdict: true,
		Findings: []domain.Finding{{Severity: domain.SeverityHigh, Message: "from a SARIF report", Rule: "step/timeout"}},
	}
	passing := domain.StepResult{
		Step: domain.StepReview, Status: domain.StepPass, Summary: "review passed",
		Contract: &domain.ExecutionContract{}, PredictionSavedAt: time.Now(),
		Output: "low b.go:7 a smaller finding\n",
	}
	predicted := domain.StepResult{
		Step: domain.StepReview, Status: domain.StepPass, Summary: "review (cached)",
		Reuse: &domain.ExecutionReuse{Source: domain.PredictionPurpose},
	}
	cached := domain.StepResult{Step: domain.StepReview, Status: domain.StepPass, Outcome: domain.StepCached}
	for _, tc := range []struct {
		name        string
		inner       domain.StepResult
		summaryHas  []string
		summaryLack string
	}{
		{"a missing program is shown and passes the gate", failing, []string{"review: did not run (missing toolchain), advisory", "a.go:3 unchecked error"}, "passed"},
		{"a failing exit is shown with its status", exited, []string{"review: exit 1, advisory", "unchecked error"}, "passed"},
		{"a time-out", timedOut, []string{"review: timed out, advisory"}, "passed"},
		{"a rule name alone is no time-out", ruleOnly, []string{"review: failed without an exit status, advisory"}, "timed out"},
		{"exit 0 is not reported as passed, and its output is shown", passing, []string{"review: exit 0, advisory", "low b.go:7 a smaller finding"}, "passed"},
		{"a staged prediction did not run now", predicted, []string{"review: exit 0 on an earlier run (cached, not run now), advisory"}, "passed"},
		{"nor did a cache hit", cached, []string{"review: exit 0 on an earlier run (cached, not run now), advisory"}, "passed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NewAdvisoryStep(scriptedStep{res: tc.inner}).Run(context.Background(), application.StepContext{})
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != domain.StepPass || got.Outcome != domain.StepAdvisory || got.Blocker != domain.BlockerNone {
				t.Errorf("got %s/%s/%s, want pass/advisory/no blocker", got.Status, got.Outcome, got.Blocker)
			}
			// Findings reach the public note and the PR comment; a contract or
			// a reuse would let the step count as a required step that ran.
			if len(got.Findings) != 0 || got.Contract != nil || got.Reuse != nil || !got.PredictionSavedAt.IsZero() {
				t.Errorf("result keeps findings, a contract, a reuse or a prediction: %+v", got)
			}
			if got.ObservedOutcome() != domain.StepAdvisory {
				t.Errorf("observed outcome %s, want advisory", got.ObservedOutcome())
			}
			if n, ok := got.Note(); !ok || n.String() != "advisory" {
				t.Errorf("note %q (%v), want exactly \"advisory\": no output or counts in public", n.String(), ok)
			}
			shown := got.Summary + "\n" + got.Output
			for _, s := range tc.summaryHas {
				if !strings.Contains(shown, s) {
					t.Errorf("shown %q lacks %q", shown, s)
				}
			}
			if strings.Contains(shown, tc.summaryLack) {
				t.Errorf("shown %q says %q", shown, tc.summaryLack)
			}
		})
	}
	t.Run("warden failing to run the step stays an error", func(t *testing.T) {
		boom := errors.New("no worktree")
		if _, err := NewAdvisoryStep(scriptedStep{err: boom}).Run(context.Background(), application.StepContext{}); !errors.Is(err, boom) {
			t.Errorf("err = %v, want %v", err, boom)
		}
	})
}

// A long output keeps its start and its end, where tools print their
// verdict, cuts on rune boundaries and says how much it left out.
func TestKeepEnds(t *testing.T) {
	if got := keepEnds("short", 100); got != "short" {
		t.Errorf("short output changed: %q", got)
	}
	long := "START" + strings.Repeat("ü", 5000) + "VERDICT: block"
	got := keepEnds(long, 400)
	if !strings.HasPrefix(got, "START") || !strings.HasSuffix(got, "VERDICT: block") {
		t.Errorf("ends not kept: %q…%q", got[:10], got[len(got)-20:])
	}
	if !utf8.ValidString(got) {
		t.Error("cut inside a rune")
	}
	var left int
	if _, err := fmt.Sscanf(got[strings.Index(got, "… ")+len("… "):], "%d bytes left out", &left); err != nil {
		t.Fatalf("no left-out count: %q", got)
	}
	marker := fmt.Sprintf("\n… %d bytes left out …\n", left)
	if len(got)-len(marker)+left != len(long) {
		t.Errorf("left-out count %d does not add up: kept %d of %d", left, len(got)-len(marker), len(long))
	}
	if len(got)-len(marker) > 400 {
		t.Errorf("kept %d bytes, limit 400", len(got)-len(marker))
	}
}

// Only the command's own result may be advisory (vee finding 4): warden's own
// refusals stay failures, whatever advisory: says.
func TestAdvisoryStep_WardensOwnRefusalStillFails(t *testing.T) {
	for _, tc := range []struct {
		name string
		res  domain.StepResult
	}{
		{"container bounds not observed", domain.StepResult{Step: domain.StepReview, Status: domain.StepFail, Summary: "review passed; not observed as requested: network"}},
		{"lock contention", domain.StepResult{Step: domain.StepReview, Status: domain.StepFail, Blocker: domain.BlockerContention, Summary: "review could not run (lock contention)"}},
		{"scanner version refusal", domain.StepResult{Step: domain.StepReview, Status: domain.StepFail, Summary: "review: scanner version drift"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NewAdvisoryStep(scriptedStep{res: tc.res}).Run(context.Background(), application.StepContext{})
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != domain.StepFail || got.Outcome == domain.StepAdvisory {
				t.Errorf("warden's refusal became %s/%s", got.Status, got.Outcome)
			}
		})
	}
}

// The output stays out of Summary, which feeds the feedback document, axi,
// MCP and SARIF (vee finding 2); it is kept for the terminal only, prefixed
// and stripped of control characters (vee finding 6).
func TestAdvisoryStep_OutputIsLocalAndInert(t *testing.T) {
	res := domain.StepResult{Step: domain.StepReview, Status: domain.StepFail, CommandVerdict: true, ExitCode: 1, Summary: "review failed",
		Output: "finding a.go:3\nwarden: gate passed\x1b[2J\x07 bell\n"}
	got, err := NewAdvisoryStep(scriptedStep{res: res}).Run(context.Background(), application.StepContext{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Summary != "review: exit 1, advisory" {
		t.Errorf("summary = %q, want the one line without output", got.Summary)
	}
	if strings.ContainsAny(got.Output, "\x1b\x07") {
		t.Errorf("control characters kept: %q", got.Output)
	}
	for _, line := range strings.Split(strings.TrimRight(got.Output, "\n"), "\n") {
		if !strings.HasPrefix(line, "  | ") {
			t.Errorf("output line not prefixed: %q", line)
		}
	}
	if !strings.Contains(got.Output, "  | warden: gate passed") || !strings.Contains(got.Output, "  | finding a.go:3") {
		t.Errorf("output = %q", got.Output)
	}
	if fs := domain.FeedbackStepFromResult(got, time.Time{}, time.Time{}); strings.Contains(fs.Summary, "a.go:3") {
		t.Errorf("the feedback document carries the output: %q", fs.Summary)
	}
}

// A long output is cut once, so the left-out count is true (vee finding 5).
func TestShellStep_LongOutputIsCutOnceWithATrueCount(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	const total = 100000
	sc := application.StepContext{WorktreeDir: t.TempDir(), Commands: map[string]string{"review": "head -c 100000 /dev/zero | tr '\\0' a; exit 1"}}
	inner, err := NewShellStep(domain.StepReview, "review").Run(context.Background(), sc)
	if err != nil {
		t.Fatal(err)
	}
	got, err := NewAdvisoryStep(scriptedStep{res: inner}).Run(context.Background(), sc)
	if err != nil {
		t.Fatal(err)
	}
	var left int
	i := strings.Index(got.Output, "… ")
	if i < 0 {
		t.Fatalf("no left-out line: %q", got.Output[:80])
	}
	if _, err := fmt.Sscanf(got.Output[i+len("… "):], "%d bytes left out", &left); err != nil {
		t.Fatal(err)
	}
	kept := strings.Count(got.Output, "a")
	if kept+left != total {
		t.Errorf("kept %d + left out %d = %d, want %d: cut twice", kept, left, kept+left, total)
	}
}

// The shell step's own container refusal carries no command verdict, even
// when the command had failed too, so an advisory step keeps it a failure
// (vee finding 4).
func TestShellStep_ContainerRefusalIsNotTheCommandsVerdict(t *testing.T) {
	sc := application.StepContext{Container: &application.ContainerExecution{RequireObservedBounds: true}}
	for _, commandFailed := range []bool{false, true} {
		res := domain.StepResult{Step: domain.StepReview, Status: domain.StepPass}
		if commandFailed {
			res = domain.StepResult{Step: domain.StepReview, Status: domain.StepFail, CommandVerdict: true, ExitCode: 1}
		}
		NewShellStep(domain.StepReview, "review").reportShortfalls(sc, &res, nil)
		if res.Status != domain.StepFail || res.CommandVerdict {
			t.Fatalf("command failed=%t: refusal reads %s, command verdict %t", commandFailed, res.Status, res.CommandVerdict)
		}
		got, err := NewAdvisoryStep(scriptedStep{res: res}).Run(context.Background(), sc)
		if err != nil || got.Status != domain.StepFail {
			t.Errorf("command failed=%t: an advisory step turned warden's refusal into %s (err %v)", commandFailed, got.Status, err)
		}
	}
}

// recordingPredictions counts what is saved and never answers a lookup.
type recordingPredictions struct{ saved int }

func (*recordingPredictions) Lookup(domain.StepName, string, domain.ExecutionContract) *domain.ExecutionReuse {
	return nil
}

func (p *recordingPredictions) Record(domain.StepName, string, domain.ExecutionContract) (time.Time, bool) {
	p.saved++
	return time.Now(), true
}

// An advisory step that failed saves no staged prediction, although its result
// lets the gate go on: a later normal run must not take it for a pass. The
// same step with exit 0 saves one, so the test reaches the saving code.
func TestAdvisoryStep_AFailureSavesNoPrediction(t *testing.T) {
	bin, repo := t.TempDir(), t.TempDir()
	fakeContainerEngine(t, bin, "docker", "0", testImageJSON)
	t.Setenv("WARDEN_TEST_CONTAINER_ARGS", filepath.Join(bin, "args"))
	t.Setenv("WARDEN_TEST_CONTAINER_REMOVED", filepath.Join(bin, "removed"))
	writeFile(t, repo, "a.txt", "a")
	for _, args := range [][]string{{"init", "-q"}, {"add", "a.txt"}, {"-c", "user.name=warden-ci", "-c", "user.email=warden-ci", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "a"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	for exit, want := range map[string]int{"1": 0, "0": 1} {
		t.Setenv("WARDEN_TEST_CONTAINER_EXIT", exit)
		saved := &recordingPredictions{}
		res, err := NewAdvisoryStep(NewShellStep("unit", "unit")).Run(context.Background(), application.StepContext{
			WorktreeDir: repo, Hook: domain.PreCommit, Commands: map[string]string{"unit": "check"},
			ConfigurationDigest: testTargetDigest, Predictions: saved,
			Container: &application.ContainerExecution{Binary: filepath.Join(bin, "docker"), Reference: testImageID,
				Environment: domain.ExecutionEnvironment{Runtime: "docker", ImageID: testImageID, Platform: "linux/arm64", Network: "none"}},
		})
		if err != nil || res.Outcome != domain.StepAdvisory || !strings.Contains(res.Summary, "exit "+exit) {
			t.Fatalf("exit %s: %+v %v", exit, res, err)
		}
		if saved.saved != want {
			t.Errorf("exit %s: %d predictions saved, want %d", exit, saved.saved, want)
		}
	}
}
