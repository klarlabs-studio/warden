package application

import (
	"context"
	"errors"
	"strings"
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

// countingSigner records how often it is asked to sign, under a chosen scheme.
type countingSigner struct {
	*fakeSigner
	algorithm string
	calls     int
	failAfter int // fail every call after this many; 0 never fails
}

func (s *countingSigner) Algorithm() string { return s.algorithm }

func (s *countingSigner) Sign(payload []byte) (string, error) {
	s.calls++
	if s.failAfter > 0 && s.calls > s.failAfter {
		return "", errors.New("signer refused")
	}
	return s.fakeSigner.Sign(payload)
}

// An SSH signer can need a touch or a confirmation per signature (an sk-* key,
// a confirming agent). A push must ask it once, for the record, and say that
// the timings went unsigned rather than leave them unsigned in silence.
func TestRunner_SSHSignerIsAskedToSignOnce(t *testing.T) {
	r, git := timedRunner(t, sequentialCfg("test", "lint"), &fakeKernel{}, newSteppingClock(nil))
	signer := &countingSigner{fakeSigner: newFakeSigner(t), algorithm: domain.AlgorithmSSH}
	r.Signer = signer

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if signer.calls != 1 {
		t.Fatalf("the SSH signer was asked %d times, want exactly 1", signer.calls)
	}
	if git.note.Timings == nil || git.note.Timings.Signature != "" {
		t.Errorf("the note keeps its timings, unsigned: %+v", git.note.Timings)
	}
	if !strings.Contains(res.TimingsUnsigned, "unsigned") || !strings.Contains(res.TimingsUnsigned, "SSH") {
		t.Errorf("the run must say why its timings are unsigned, got %q", res.TimingsUnsigned)
	}
}

func TestRunner_LocalKeySignsTimingsWithoutANotice(t *testing.T) {
	r, git := timedRunner(t, sequentialCfg("test", "lint"), &fakeKernel{}, newSteppingClock(nil))
	r.Signer = newFakeSigner(t)

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if !git.note.TimingsSigned() || res.TimingsUnsigned != "" {
		t.Errorf("signed: %v, notice: %q; want signed timings and no notice", git.note.TimingsSigned(), res.TimingsUnsigned)
	}
}

// A timings signature that fails is reported, and costs nothing else: the
// record stays signed and the run passes.
func TestRunner_TimingsSigningFailureIsReported(t *testing.T) {
	r, git := timedRunner(t, sequentialCfg("test", "lint"), &fakeKernel{}, newSteppingClock(nil))
	r.Signer = &countingSigner{fakeSigner: newFakeSigner(t), algorithm: domain.AlgorithmEd25519, failAfter: 1}

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != domain.OutcomePassed || !git.note.VerifySignature() {
		t.Fatalf("outcome %s, record verifies %v: a timings signature must cost nothing else", res.Outcome, git.note.VerifySignature())
	}
	if !strings.Contains(res.TimingsUnsigned, "signer refused") {
		t.Errorf("want the signer's reason, got %q", res.TimingsUnsigned)
	}
}

// A run that ends in an infrastructure error still reports where its time
// went: the step it was in is marked error with the time it took, the rest
// not_run.
func TestRunner_TimingsSurviveAnInfrastructureError(t *testing.T) {
	for _, parallel := range []bool{false, true} {
		cfg := sequentialCfg("test", "lint", "credentials")
		cfg.Parallel = boolPtr(parallel)
		clock := newSteppingClock(nil)
		kernel := &fakeKernel{execErr: errors.New("engine went away")}
		r, _ := timedRunner(t, cfg, kernel, clock)

		res, err := r.Run(context.Background(), domain.PrePush)
		if err == nil {
			t.Fatalf("parallel=%v: want the kernel error", parallel)
		}
		if res.Timings == nil || res.RunID == "" || res.Hook != domain.PrePush {
			t.Fatalf("parallel=%v: an errored run must still carry its timings and identity, got %+v", parallel, res)
		}
		test := stepTiming(t, res.Timings, "test")
		if test.Status != domain.TimingError || test.DurationMS == nil || test.FinishedAt == "" {
			t.Errorf("parallel=%v: the step in progress must be timed as error, got %+v", parallel, test)
		}
		if !parallel {
			if lint := stepTiming(t, res.Timings, "lint"); lint.Status != domain.TimingNotRun {
				t.Errorf("a step after the error must be not_run, got %+v", lint)
			}
		}
		if len(res.Timings.Batches) != 1 {
			t.Errorf("parallel=%v: the interrupted batch is timed, got %+v", parallel, res.Timings.Batches)
		}
	}
}

// An agent step whose isolation clone failed is timed from the attempt, not
// recorded as instantaneous.
func TestRunner_IsolationFailureIsTimed(t *testing.T) {
	clock := newSteppingClock(nil)
	wt := &fakeWorktree{dir: "/wt", headSHA: "sha1", cloneErr: errors.New("disk full"),
		onClone: func() { clock.now = clock.now.Add(700 * time.Millisecond) }}
	policy := guardPolicy("strict@1", false, domain.StepReview)
	run := domain.NewRun("t", domain.PrePush, policy, "main")
	rec := newTimingRecorder(clock.Now, policy.Batches())
	r := &Runner{}
	if err := r.runBatch(context.Background(), run, &fakeKernel{}, policy.Steps, wt, newWorktreeRegistry(), policy, rec); err != nil {
		t.Fatal(err)
	}
	review := stepTiming(t, rec.timings(), domain.StepReview)
	wantDuration(t, review, 700)
	if review.Status != domain.TimingFail {
		t.Errorf("review = %+v, want a timed failure", review)
	}
}

// In a parallel batch, a step that finished before a sibling's infrastructure
// error keeps its own verdict; only the steps still in flight are errors.
func TestRunner_FinishedSiblingKeepsItsVerdictOnABatchError(t *testing.T) {
	clock := newSteppingClock(map[domain.StepName]time.Duration{"test": time.Second})
	kernel := &fakeKernel{batchErr: map[domain.StepName]error{"lint": errors.New("engine went away")}}
	r, _ := timedRunner(t, prePushCfg(), kernel, clock)

	res, err := r.Run(context.Background(), domain.PrePush)
	if err == nil {
		t.Fatal("want the batch error")
	}
	if test := stepTiming(t, res.Timings, "test"); test.Status != domain.TimingPass {
		t.Errorf("test finished before the error and must keep its verdict, got %+v", test)
	}
	if lint := stepTiming(t, res.Timings, "lint"); lint.Status != domain.TimingError || lint.DurationMS == nil {
		t.Errorf("lint was in flight and must be a timed error, got %+v", lint)
	}
}

// ADR 0019: a step warden stopped because its budget ran out reads
// timed_out, not fail. The gate still fails and writes no note; only the name
// of the outcome changes.
func TestRunner_TimingsForAStepStoppedByItsBudget(t *testing.T) {
	clock := newSteppingClock(map[domain.StepName]time.Duration{"test": 2 * time.Second})
	kernel := &fakeKernel{results: map[domain.StepName]domain.StepResult{
		"test": {Step: "test", Status: domain.StepFail, Summary: "test timed out", TimedOut: true,
			Findings: []domain.Finding{{Severity: domain.SeverityHigh, Rule: domain.RuleStepTimeout, Message: "test timed out after 2s"}}},
	}}
	r, git := timedRunner(t, sequentialCfg("test", "lint"), kernel, clock)

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != domain.OutcomeFailed {
		t.Fatalf("outcome = %s; a timeout still fails the gate", res.Outcome)
	}
	if git.wroteNote {
		t.Error("a timed-out gate wrote a note")
	}
	test := stepTiming(t, res.Timings, "test")
	wantDuration(t, test, 2000)
	if test.Status != domain.TimingTimedOut {
		t.Errorf("test status = %q, want timed_out", test.Status)
	}
	if lint := stepTiming(t, res.Timings, "lint"); lint.Status != domain.TimingNotRun {
		t.Errorf("lint after a timeout = %q, want not_run", lint.Status)
	}
}

// ADR 0019, decision 4: a failure warden did not stop is no timeout, whatever
// the tool printed (go test's own ten-minute panic is a plain exit), and an
// advisory step that timed out stays advisory.
func TestRunner_OnlyWardensOwnBudgetIsTimedOut(t *testing.T) {
	clock := newSteppingClock(nil)
	kernel := &fakeKernel{results: map[domain.StepName]domain.StepResult{
		"test": {Step: "test", Status: domain.StepFail, Summary: "test failed (exit 2)",
			Findings: []domain.Finding{{Severity: domain.SeverityHigh, Message: "panic: test timed out after 10m0s"}}},
		"review": {Step: "review", Status: domain.StepPass, Outcome: domain.StepAdvisory,
			Findings: []domain.Finding{{Severity: domain.SeverityHigh, Rule: "step/timeout", Message: "review timed out after 1s"}}},
	}}
	cfg := prePushCfg()
	cfg.Steps["pre_push"] = []domain.StepName{"review", "test"}
	cfg.Parallel = boolPtr(false)
	r, _ := timedRunner(t, cfg, kernel, clock)

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if got := stepTiming(t, res.Timings, "test").Status; got != domain.TimingFail {
		t.Errorf("a tool's own limit = %q, want fail", got)
	}
	if got := stepTiming(t, res.Timings, "review").Status; got != domain.TimingAdvisory {
		t.Errorf("an advisory step that timed out = %q, want advisory", got)
	}
}

// A finding that only names the timeout rule, as a tool's SARIF ruleId can,
// is not warden's own kill: only the executor's mark makes timed_out.
func TestRunner_ARuleNameAloneIsNoTimeout(t *testing.T) {
	clock := newSteppingClock(nil)
	kernel := &fakeKernel{results: map[domain.StepName]domain.StepResult{
		"test": {Step: "test", Status: domain.StepFail, Summary: "test failed",
			Findings: []domain.Finding{{Severity: domain.SeverityHigh, Rule: domain.RuleStepTimeout, Message: "from a SARIF report"}}},
	}}
	r, _ := timedRunner(t, sequentialCfg("test"), kernel, clock)
	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if got := stepTiming(t, res.Timings, "test").Status; got != domain.TimingFail {
		t.Errorf("status = %q, want fail: a rule name is not warden's own kill", got)
	}
}
