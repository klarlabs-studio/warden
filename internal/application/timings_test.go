package application

import (
	"context"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

// steppingClock is a clock that only moves while a step runs: each step
// advances it by its scripted cost, so every expected duration is exact.
type steppingClock struct {
	now  time.Time
	cost map[domain.StepName]time.Duration
}

func newSteppingClock(cost map[domain.StepName]time.Duration) *steppingClock {
	return &steppingClock{now: time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC), cost: cost}
}

func (c *steppingClock) Now() time.Time { return c.now }

func (c *steppingClock) during(step domain.StepName) { c.now = c.now.Add(c.cost[step]) }

func timedRunner(t *testing.T, cfg domain.Config, kernel *fakeKernel, clock *steppingClock) (*Runner, *fakeGit) {
	t.Helper()
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel.during = clock.during
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, cfg)
	r.Now = clock.Now
	return r, git
}

func sequentialCfg(steps ...domain.StepName) domain.Config {
	cfg := prePushCfg()
	cfg.Steps["pre_push"] = steps
	cfg.Parallel = boolPtr(false)
	return cfg
}

func stepTiming(t *testing.T, tm *domain.RunTimings, step domain.StepName) domain.StepTiming {
	t.Helper()
	if tm == nil {
		t.Fatal("the run recorded no timings")
	}
	for _, s := range tm.Steps {
		if s.Step == step {
			return s
		}
	}
	t.Fatalf("no timing for step %s in %+v", step, tm.Steps)
	return domain.StepTiming{}
}

func wantDuration(t *testing.T, s domain.StepTiming, want int64) {
	t.Helper()
	if s.DurationMS == nil {
		t.Fatalf("%s: no duration recorded", s.Step)
	}
	if *s.DurationMS != want {
		t.Errorf("%s: duration = %dms, want %dms", s.Step, *s.DurationMS, want)
	}
	if s.StartedAt == "" || s.FinishedAt == "" {
		t.Errorf("%s: a step that ran must carry its start and finish", s.Step)
	}
}

func TestRunner_TimingsPerSequentialStep(t *testing.T) {
	clock := newSteppingClock(map[domain.StepName]time.Duration{"test": 2 * time.Second, "lint": 3 * time.Second})
	r, _ := timedRunner(t, sequentialCfg("test", "lint"), &fakeKernel{}, clock)

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	tm := res.Timings
	test, lint := stepTiming(t, tm, "test"), stepTiming(t, tm, "lint")
	wantDuration(t, test, 2000)
	wantDuration(t, lint, 3000)
	if test.Status != domain.TimingPass || test.Outcome != domain.StepExecuted {
		t.Errorf("test: status %q outcome %q, want pass/executed", test.Status, test.Outcome)
	}
	if test.Batch != 1 || lint.Batch != 2 {
		t.Errorf("sequential steps run in their own batches, got %d and %d", test.Batch, lint.Batch)
	}
	if len(tm.Batches) != 2 || tm.Batches[0].Parallel || tm.Batches[1].DurationMS != 3000 {
		t.Errorf("batches = %+v", tm.Batches)
	}
	if tm.DurationMS != 5000 {
		t.Errorf("validation took %dms, want 5000", tm.DurationMS)
	}
}

// A parallel batch is reported as one span: its steps launch together, and the
// batch costs the run what its slowest step costs, not the sum.
func TestRunner_TimingsForAParallelBatch(t *testing.T) {
	clock := newSteppingClock(map[domain.StepName]time.Duration{"test": 2 * time.Second, "lint": 3 * time.Second})
	r, _ := timedRunner(t, prePushCfg(), &fakeKernel{}, clock)

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	tm := res.Timings
	if tm == nil || len(tm.Batches) != 1 {
		t.Fatalf("want one batch, got %+v", tm)
	}
	b := tm.Batches[0]
	if !b.Parallel || b.Index != 1 || len(b.Steps) != 2 {
		t.Errorf("batch = %+v, want parallel batch 1 of [test lint]", b)
	}
	// The fake kernel runs the batch's steps one after another while the real
	// one overlaps them; either way each step is timed from the batch's launch.
	wantDuration(t, stepTiming(t, tm, "test"), 2000)
	wantDuration(t, stepTiming(t, tm, "lint"), 5000)
	if b.DurationMS != 5000 {
		t.Errorf("batch duration = %dms, want 5000", b.DurationMS)
	}
}

// Every planned step appears: the failing one with its duration, and the step
// the failure pre-empted as not_run, with no times rather than invented ones.
func TestRunner_TimingsForFailedAndUnreachedSteps(t *testing.T) {
	clock := newSteppingClock(map[domain.StepName]time.Duration{"test": 4 * time.Second, "lint": time.Second})
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{"test": domain.StepFail}}
	r, _ := timedRunner(t, sequentialCfg("test", "lint"), kernel, clock)

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != domain.OutcomeFailed {
		t.Fatalf("outcome = %s, want failed", res.Outcome)
	}
	test := stepTiming(t, res.Timings, "test")
	wantDuration(t, test, 4000)
	if test.Status != domain.TimingFail {
		t.Errorf("test status = %q, want fail", test.Status)
	}
	lint := stepTiming(t, res.Timings, "lint")
	if lint.Status != domain.TimingNotRun || lint.DurationMS != nil || lint.StartedAt != "" || lint.Outcome != "" {
		t.Errorf("an unreached step must be not_run with no times, got %+v", lint)
	}
	if lint.Batch != 2 {
		t.Errorf("an unreached step still names its planned batch, got %d", lint.Batch)
	}
	if len(res.Timings.Batches) != 1 {
		t.Errorf("only batches that ran are timed, got %+v", res.Timings.Batches)
	}
}

func TestRunner_TimingsForASkippedStep(t *testing.T) {
	clock := newSteppingClock(nil)
	kernel := &fakeKernel{results: map[domain.StepName]domain.StepResult{
		"lint": {Step: "lint", Status: domain.StepPass, Outcome: domain.StepSkipped, OutcomeReason: "nothing configured"},
	}}
	r, _ := timedRunner(t, sequentialCfg("test", "lint"), kernel, clock)

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	lint := stepTiming(t, res.Timings, "lint")
	wantDuration(t, lint, 0)
	if lint.Outcome != domain.StepSkipped || lint.Status != domain.TimingPass {
		t.Errorf("lint = %+v, want a passing skipped step", lint)
	}
}

func TestRunner_TimingsOnPreCommit(t *testing.T) {
	clock := newSteppingClock(map[domain.StepName]time.Duration{"lint": 1500 * time.Millisecond})
	cfg := domain.Config{
		Hooks: domain.HookConfig{PreCommit: true},
		Steps: map[string][]domain.StepName{"pre_commit": {"lint"}},
	}
	r, _ := timedRunner(t, cfg, &fakeKernel{}, clock)

	res, err := r.Run(context.Background(), domain.PreCommit)
	if err != nil {
		t.Fatal(err)
	}
	if res.RunID != "run_test" {
		t.Errorf("run id = %q, want run_test", res.RunID)
	}
	wantDuration(t, stepTiming(t, res.Timings, "lint"), 1500)
}

// The note carries the same figures, signed by the record's key, and the
// record's own signature is untouched by them.
func TestRunner_PrePushNoteCarriesSignedTimings(t *testing.T) {
	clock := newSteppingClock(map[domain.StepName]time.Duration{"test": time.Second, "lint": time.Second})
	r, git := timedRunner(t, sequentialCfg("test", "lint"), &fakeKernel{}, clock)
	r.Signer = newFakeSigner(t)

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if git.note.Timings == nil {
		t.Fatal("the note must carry the run's timings")
	}
	if git.note.Timings.DurationMS != res.Timings.DurationMS || len(git.note.Timings.Steps) != 2 {
		t.Errorf("note timings %+v differ from the run's %+v", git.note.Timings, res.Timings)
	}
	if !git.note.VerifySignature() {
		t.Fatal("the record's signature must still verify")
	}
	if !git.note.TimingsSigned() {
		t.Fatal("the note's timings must be signed by the record's key")
	}
}

func TestRunner_UnsignedNoteCarriesUnsignedTimings(t *testing.T) {
	r, git := timedRunner(t, sequentialCfg("test", "lint"), &fakeKernel{}, newSteppingClock(nil))

	if _, err := r.Run(context.Background(), domain.PrePush); err != nil {
		t.Fatal(err)
	}
	if git.note.Timings == nil {
		t.Fatal("an unsigned note still carries its timings")
	}
	if git.note.Timings.Signature != "" || git.note.TimingsSigned() {
		t.Error("an unsigned record cannot have signed timings")
	}
}

// Timings observe the run; they never decide it. A wall clock stepped
// backwards mid-run yields zero durations and the same verdict.
func TestRunner_TimingsNeverChangeTheVerdict(t *testing.T) {
	clock := newSteppingClock(map[domain.StepName]time.Duration{"test": -time.Hour, "lint": -time.Minute})
	r, git := timedRunner(t, sequentialCfg("test", "lint"), &fakeKernel{}, clock)
	r.Signer = newFakeSigner(t)

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != domain.OutcomePassed || !git.wroteNote {
		t.Fatalf("outcome = %s (note written: %v), want a passing, attested run", res.Outcome, git.wroteNote)
	}
	wantDuration(t, stepTiming(t, res.Timings, "test"), 0)
	if res.Timings.DurationMS != 0 {
		t.Errorf("validation duration = %d, want 0 for a backwards clock", res.Timings.DurationMS)
	}
}
