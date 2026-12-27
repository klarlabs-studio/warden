package application

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

// fakeQueue is a gate prefix as the runner sees it. It records when it was
// entered and released relative to the steps the kernel ran.
type fakeQueue struct {
	kernel *fakeKernel
	clock  *time.Time
	wait   time.Duration
	err    error
	// notice and releaseNotice are what the slot reports.
	notice, releaseNotice string

	entered     int
	repo        string
	ranAtEnter  int
	released    int
	ranAtRelase int
}

func (q *fakeQueue) Enter(_ context.Context, repo string) (GateSlot, error) {
	q.entered++
	q.repo = repo
	q.ranAtEnter = len(q.kernel.ran)
	if q.clock != nil {
		*q.clock = q.clock.Add(q.wait)
	}
	if q.err != nil {
		return nil, q.err
	}
	return fakeSlot{q}, nil
}

type fakeSlot struct{ q *fakeQueue }

func (s fakeSlot) Notice() string { return s.q.notice }
func (s fakeSlot) Release() string {
	s.q.released++
	s.q.ranAtRelase = len(s.q.kernel.ran)
	return s.q.releaseNotice
}

func queuedRunner(t *testing.T, kernel *fakeKernel, q *fakeQueue) *Runner {
	t.Helper()
	git := &fakeGit{gitDir: "/src/shop/.git/worktrees/fix-1", root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, prePushCfg())
	q.kernel = kernel
	r.GateQueue = q
	return r
}

// #542: a configured prefix wraps exactly the pre-push gate's steps: entered
// once before the first step, released once after the last, and named by the
// repository, not the linked worktree.
func TestGateQueue_WrapsThePrePushSteps(t *testing.T) {
	kernel := &fakeKernel{}
	q := &fakeQueue{}
	res, err := queuedRunner(t, kernel, q).Run(context.Background(), domain.PrePush)
	if err != nil || res.Outcome != domain.OutcomePassed {
		t.Fatalf("outcome %s, err %v", res.Outcome, err)
	}
	if q.entered != 1 || q.ranAtEnter != 0 {
		t.Errorf("entered %d times, after %d steps; want once, before any", q.entered, q.ranAtEnter)
	}
	if q.released != 1 || q.ranAtRelase != len(kernel.ran) || len(kernel.ran) == 0 {
		t.Errorf("released %d times after %d of %d steps; want once, after all", q.released, q.ranAtRelase, len(kernel.ran))
	}
	if q.repo != "shop" {
		t.Errorf("<repo> = %q, want the repository's name %q", q.repo, "shop")
	}
	if strings.Contains(strings.Join(res.Warnings, "\n"), "prefix") {
		t.Errorf("a prefix that admitted the gate left a notice: %v", res.Warnings)
	}
}

// #542 test 10: --attest-only and pre-commit never start the prefix.
func TestGateQueue_NotForAttestOnlyOrPreCommit(t *testing.T) {
	kernel := &fakeKernel{}
	q := &fakeQueue{}
	r := queuedRunner(t, kernel, q)
	r.Settings.AttestOnly = true
	if _, err := r.Run(context.Background(), domain.PrePush); err != nil {
		t.Fatal(err)
	}
	if q.entered != 0 {
		t.Errorf("--attest-only entered the prefix %d times", q.entered)
	}
	cfg := prePushCfg()
	cfg.Hooks.PreCommit = true
	cfg.Steps["pre_commit"] = []domain.StepName{domain.StepLint}
	r = queuedRunner(t, kernel, q)
	r.Configs = fakeConfigs{cfg: cfg}
	if _, err := r.Run(context.Background(), domain.PreCommit); err != nil {
		t.Fatal(err)
	}
	if q.entered != 0 {
		t.Errorf("pre-commit entered the prefix %d times", q.entered)
	}
}

// #542 tests 2, 3, 5, 6: what the prefix did is a notice and nothing else. The
// gate runs either way, and the result, the record and the outcome are the
// gate's own.
func TestGateQueue_APrefixNeverDecidesTheResult(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		notice, releaseNotice string
		fail                  bool
		want                  domain.Outcome
	}{
		{name: "prefix failed, gate passes", notice: "gate prefix failed (q: not found), running the gate without it", want: domain.OutcomePassed},
		{name: "prefix failed, gate fails", notice: "gate prefix failed (q: not found), running the gate without it", fail: true, want: domain.OutcomeFailed},
		{name: "working prefix, gate fails", fail: true, want: domain.OutcomeFailed},
		{name: "prefix ended during the gate", releaseNotice: "gate prefix ended before the gate finished (exit 137)", want: domain.OutcomePassed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kernel := &fakeKernel{}
			if tc.fail {
				kernel.outcomes = map[domain.StepName]domain.StepStatus{domain.StepTest: domain.StepFail}
			}
			q := &fakeQueue{notice: tc.notice, releaseNotice: tc.releaseNotice}
			res, err := queuedRunner(t, kernel, q).Run(context.Background(), domain.PrePush)
			if err != nil {
				t.Fatal(err)
			}
			if res.Outcome != tc.want {
				t.Errorf("outcome %s, want %s", res.Outcome, tc.want)
			}
			if len(kernel.ran) == 0 {
				t.Error("the gate did not run")
			}
			if (res.Record != nil) != (tc.want == domain.OutcomePassed) {
				t.Errorf("record written = %v for outcome %s", res.Record != nil, res.Outcome)
			}
			all := strings.Join(res.Warnings, "\n")
			for _, n := range []string{tc.notice, tc.releaseNotice} {
				if n != "" && !strings.Contains(all, n) {
					t.Errorf("warnings %v lack %q", res.Warnings, n)
				}
			}
			if tc.notice == "" && tc.releaseNotice == "" && strings.Contains(all, "prefix") {
				t.Errorf("a gate failure is reported as the prefix's: %v", res.Warnings)
			}
			if tc.fail && strings.Contains(res.Message, "prefix") {
				t.Errorf("message blames the prefix: %q", res.Message)
			}
		})
	}
}

// #542 test 9: a push cancelled while the prefix waits runs no gate.
func TestGateQueue_CancelledWaitRunsNoGate(t *testing.T) {
	kernel := &fakeKernel{}
	q := &fakeQueue{err: context.Canceled}
	_, err := queuedRunner(t, kernel, q).Run(context.Background(), domain.PrePush)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want the cancellation", err)
	}
	if len(kernel.ran) != 0 {
		t.Errorf("steps ran after a cancelled wait: %v", kernel.ran)
	}
}

// #542: the wait is its own figure and stays out of validation.
func TestGateQueue_WaitIsTimedApart(t *testing.T) {
	kernel := &fakeKernel{}
	clock := time.Unix(1000, 0).UTC()
	q := &fakeQueue{clock: &clock, wait: 4*time.Minute + 12*time.Second}
	r := queuedRunner(t, kernel, q)
	r.Now = func() time.Time { return clock }
	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if res.QueuedMS == nil || *res.QueuedMS != 252000 {
		t.Fatalf("queued = %v, want 252000 ms", res.QueuedMS)
	}
	if res.Timings == nil || res.Timings.DurationMS != 0 {
		t.Errorf("validation took %v, want the wait left out (0 on a stopped clock)", res.Timings)
	}
}

// #542 test 1: no prefix, no wait, no figure, no notice.
func TestGateQueue_UnsetChangesNothing(t *testing.T) {
	kernel := &fakeKernel{}
	git := &fakeGit{gitDir: t.TempDir(), root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	res, err := newRunner(t, git, kernel, fakeApprover{approve: true}, prePushCfg()).Run(context.Background(), domain.PrePush)
	if err != nil || res.Outcome != domain.OutcomePassed {
		t.Fatalf("outcome %s, err %v", res.Outcome, err)
	}
	if res.QueuedMS != nil || strings.Contains(strings.Join(res.Warnings, "\n"), "prefix") {
		t.Errorf("queued %v, warnings %v; want no wait and no prefix notice", res.QueuedMS, res.Warnings)
	}
}

func TestRepoNameOf(t *testing.T) {
	for in, want := range map[string]string{
		"/src/shop/.git":                  "shop",
		"/src/shop/.git/worktrees/fix-12": "shop",
		"/srv/git/shop.git":               "shop",
		"/src/shop/.git/":                 "shop",
	} {
		if got := RepoNameOf(in); got != want {
			t.Errorf("RepoNameOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// #542 review: git opens its connection before the pre-push hook, so a long
// wait for the prefix can leave it idle until the remote closes it, and git's
// own push fails after the gate passed and its note was published. The next
// push of the same commit reuses that pass (ADR 0016) and never enters the
// prefix: no second wait, no steps.
func TestGateQueue_APushThatReusesAPassedGateNeverQueues(t *testing.T) {
	rig := newReuseRig(t)
	q := &fakeQueue{kernel: rig.kernel}
	rig.r.GateQueue = q
	rig.first(t)
	if q.entered != 1 || q.released != 1 {
		t.Fatalf("the first push entered the prefix %d and released it %d times, want once each", q.entered, q.released)
	}
	res, reused := rig.second(t)
	if !reused {
		t.Fatalf("the retry did not reuse the pass: %+v", res)
	}
	if q.entered != 1 {
		t.Errorf("the retry entered the prefix again (%d entries)", q.entered)
	}
	if res.QueuedMS != nil {
		t.Errorf("the retry reports a wait of %d ms", *res.QueuedMS)
	}
}

// #546: a queue wait cancelled from the queue's side, by an exit status the
// user named, runs no gate: no step starts and the run ends with the
// cancellation, as a cancelled push does.
func TestGateQueue_ACancelledPrefixRunsNoGate(t *testing.T) {
	kernel := &fakeKernel{}
	q := &fakeQueue{err: &GateQueueEnded{How: "exit 9", Cancelled: true}}
	_, err := queuedRunner(t, kernel, q).Run(context.Background(), domain.PrePush)
	if !errors.Is(err, ErrGateQueueEnded) {
		t.Fatalf("err = %v, want the queue's cancellation", err)
	}
	if err.Error() != "gate prefix cancelled (exit 9); no gate ran, push again to requeue" {
		t.Errorf("message %q", err.Error())
	}
	if len(kernel.ran) != 0 {
		t.Errorf("steps ran after a cancelled wait: %v", kernel.ran)
	}
}

// #589: a wait counts also when the run ends in an error, during the wait or
// after it. A prefix that never ran is no wait.
func TestGateQueue_AFailedRunStillSaysHowLongItWaited(t *testing.T) {
	for name, tc := range map[string]struct {
		queue error
		after error
		want  bool
	}{
		"cancelled while it waited":      {queue: context.Canceled, want: true},
		"the prefix ended without a yes": {queue: &GateQueueEnded{How: "exit 9", Cancelled: true}, want: true},
		"interrupted during the checks":  {after: context.Canceled, want: true},
		"the prefix cannot be used":      {queue: fmt.Errorf("x: %w", ErrGateQueueUnusable)},
	} {
		t.Run(name, func(t *testing.T) {
			clock := time.Unix(1_800_000_000, 0)
			kernel := &fakeKernel{execErr: tc.after}
			r := queuedRunner(t, kernel, &fakeQueue{err: tc.queue, wait: 7 * time.Second, clock: &clock})
			r.Now = func() time.Time { return clock }
			res, err := r.Run(context.Background(), domain.PrePush)
			if err == nil {
				t.Fatal("the run did not fail")
			}
			if got := res.QueuedMS != nil && *res.QueuedMS == 7000; got != tc.want {
				t.Errorf("queued %v, want it recorded: %v", res.QueuedMS, tc.want)
			}
		})
	}
}
