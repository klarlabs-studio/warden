package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/service"
)

func i64(v int64) *int64 { return &v }

func runTimingsFixture() *domain.RunTimings {
	return &domain.RunTimings{
		StartedAt:  "2026-12-15T09:00:00.000Z",
		FinishedAt: "2026-12-15T09:04:10.000Z",
		DurationMS: 250_000,
		Batches: []domain.BatchTiming{
			{Index: 1, Steps: []domain.StepName{"rebase"}, DurationMS: 1_200},
			{Index: 2, Steps: []domain.StepName{"test", "lint", "credentials"}, Parallel: true, DurationMS: 248_000},
		},
		Steps: []domain.StepTiming{
			{Step: "rebase", Batch: 1, Status: domain.TimingPass, Outcome: domain.StepExecuted, DurationMS: i64(1_200)},
			{Step: "test", Batch: 2, Status: domain.TimingFail, Outcome: domain.StepExecuted, DurationMS: i64(247_900)},
			{Step: "lint", Batch: 2, Status: domain.TimingPass, Outcome: domain.StepCached, DurationMS: i64(4)},
			{Step: "credentials", Batch: 2, Status: domain.TimingPass, Outcome: domain.StepExecuted, DurationMS: i64(350)},
			{Step: "document", Batch: 3, Status: domain.TimingNotRun},
		},
	}
}

func TestRenderTimings_EveryStepAndParallelBatch(t *testing.T) {
	var out bytes.Buffer
	renderTimings(&out, runTimingsFixture())
	got := out.String()
	for _, want := range []string{
		"warden: step timings (validation 4m10s)",
		"rebase", "1.2s",
		"test", "4m8s", "fail",
		"lint", "cached",
		"credentials", "350ms",
		"document", "not run",
		"batch 2 (parallel: test, lint, credentials): 4m8s",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
	// A sequential batch is the step itself; it gets no batch line.
	if strings.Contains(got, "batch 1") {
		t.Errorf("a single-step batch must not be repeated as a batch line:\n%s", got)
	}
}

func TestRenderTimings_NothingWithoutTimings(t *testing.T) {
	var out bytes.Buffer
	renderTimings(&out, nil)
	renderTimings(&out, &domain.RunTimings{})
	if out.Len() != 0 {
		t.Errorf("no timings must print nothing, got %q", out.String())
	}
}

// The verdict line stays first and the exit code is unchanged: timings are
// reported, never weighed.
func TestRunPrePushExit_PrintsTimingsAfterTheVerdict(t *testing.T) {
	res := application.RunResult{Outcome: domain.OutcomeFailed, Message: "step test failed", Timings: runTimingsFixture()}
	var out bytes.Buffer
	withTimings := runPrePushExit(res, &out)
	res.Timings = nil
	without := runPrePushExit(res, &bytes.Buffer{})
	if withTimings != without {
		t.Fatalf("timings changed the exit code: %d vs %d", withTimings, without)
	}
	got := out.String()
	verdict, timings := strings.Index(got, "step test failed"), strings.Index(got, "step timings")
	if verdict < 0 || timings < verdict {
		t.Errorf("want the verdict first, then the timings:\n%s", got)
	}
}

func TestParseRunArgs(t *testing.T) {
	cases := []struct {
		args       []string
		attestOnly bool
		path       string
		bad        bool
	}{
		{args: nil},
		{args: []string{"--attest-only"}, attestOnly: true},
		{args: []string{"--timings-json", "t.json"}, path: "t.json"},
		{args: []string{"--attest-only", "--timings-json=out/t.json"}, attestOnly: true, path: "out/t.json"},
		{args: []string{"--timings-json"}, bad: true},
		{args: []string{"--timings-json="}, bad: true},
		{args: []string{"--bogus"}, bad: true},
	}
	for _, c := range cases {
		opts, err := parseRunArgs(c.args)
		if c.bad {
			if err == nil {
				t.Errorf("%v: want an error", c.args)
			}
			continue
		}
		if err != nil {
			t.Errorf("%v: %v", c.args, err)
			continue
		}
		if opts.attestOnly != c.attestOnly || opts.timingsPath != c.path {
			t.Errorf("%v: got %+v", c.args, opts)
		}
	}
}

func TestWriteTimingsReport(t *testing.T) {
	path := filepath.Join(t.TempDir(), "timings.json")
	res := application.RunResult{
		RunID:   "run_1",
		Hook:    domain.PrePush,
		Outcome: domain.OutcomePassed,
		Record:  &domain.RunRecord{CommitSHA: "abc123"},
		Timings: runTimingsFixture(),
	}
	if err := writeTimingsReport(path, res); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got domain.TimingsReport
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Schema != domain.TimingsSchema || got.RunID != "run_1" || got.Hook != domain.PrePush ||
		got.Outcome != domain.OutcomePassed || got.CommitSHA != "abc123" {
		t.Errorf("report header = %+v", got)
	}
	if got.Timings == nil || len(got.Timings.Steps) != 5 || got.Timings.Steps[4].Status != domain.TimingNotRun {
		t.Errorf("report timings = %+v", got.Timings)
	}
}

// A failing run writes its timings too: it is the run whose time matters, and
// it has no note to read them from.
func TestWriteTimingsReport_FailedRunHasNoCommit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "timings.json")
	res := application.RunResult{RunID: "run_2", Hook: domain.PrePush, Outcome: domain.OutcomeFailed, Timings: runTimingsFixture()}
	if err := writeTimingsReport(path, res); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "commit_sha") {
		t.Errorf("a run that attested nothing must name no commit:\n%s", raw)
	}
}

// Writing the report is reporting: a failure is a warning, and the exit code
// stays the run's own.
func TestReportTimings_WriteFailureIsOnlyAWarning(t *testing.T) {
	var stderr bytes.Buffer
	bad := filepath.Join(t.TempDir(), "missing-dir", "timings.json")
	reportTimings(bad, application.RunResult{Timings: runTimingsFixture()}, &stderr)
	if !strings.Contains(stderr.String(), "could not write step timings") {
		t.Errorf("want a warning, got %q", stderr.String())
	}
	stderr.Reset()
	reportTimings("", application.RunResult{Timings: runTimingsFixture()}, &stderr)
	if stderr.Len() != 0 {
		t.Errorf("no path, no output: %q", stderr.String())
	}
}

func TestPrintVerifyJSON_IncludesTimings(t *testing.T) {
	rec := &domain.RunRecord{CommitSHA: "abc", Timings: runTimingsFixture()}
	var out bytes.Buffer
	_ = printVerifyJSON(&out, &bytes.Buffer{}, service.VerifyResult{SHA: "abc", Record: rec}, service.ScopeClaim{Kind: service.ScopeClaimNone}, false, false)
	var got map[string]json.RawMessage
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["timings"]; !ok {
		t.Errorf("verify --json must expose the note's timings: %s", out.String())
	}
	if string(got["timings_signed"]) != "false" {
		t.Errorf("unsigned timings must report timings_signed false, got %s", got["timings_signed"])
	}
}
