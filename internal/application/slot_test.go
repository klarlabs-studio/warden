package application

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

// duringQueue is a fakeQueue during whose wait something happens.
type duringQueue struct {
	*fakeQueue
	during func()
}

func (q duringQueue) Enter(ctx context.Context, repo string) (GateSlot, error) {
	if q.during != nil {
		q.during()
	}
	return q.fakeQueue.Enter(ctx, repo)
}

type lightRig struct {
	r      *Runner
	git    *fakeGit
	kernel *fakeKernel
	queue  *fakeQueue
	cfg    *domain.Config
}

type editedConfig struct{ cfg *domain.Config }

func (c editedConfig) Load() (domain.Config, error) { return *c.cfg, nil }

// lightRigFor gates test and lint at pre-push, behind a queue, with light
// declared light.
func lightRigFor(t *testing.T, light ...string) *lightRig {
	t.Helper()
	kernel, q := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}, &fakeQueue{}
	r := queuedRunner(t, kernel, q)
	cfg := prePushCfg()
	cfg.LightSteps = light
	r.Configs = editedConfig{&cfg}
	return &lightRig{r: r, git: r.Git.(*fakeGit), kernel: kernel, queue: q, cfg: &cfg}
}

func (l *lightRig) run(t *testing.T) (RunResult, error) {
	t.Helper()
	return l.r.Run(context.Background(), domain.PrePush)
}

func TestLightSteps_RunBeforeTheQueue(t *testing.T) {
	l := lightRigFor(t, "lint")
	res, err := l.run(t)
	if err != nil || res.Outcome != domain.OutcomePassed {
		t.Fatalf("outcome %s, err %v", res.Outcome, err)
	}
	if !slices.Equal(l.kernel.ran, []domain.StepName{"lint", "test"}) || l.queue.entered != 1 || l.queue.ranAtEnter != 1 || l.queue.released != 1 {
		t.Errorf("ran %v, entered %d after %d steps, released %d", l.kernel.ran, l.queue.entered, l.queue.ranAtEnter, l.queue.released)
	}
	// One note for both halves, its steps in the policy's order.
	if !l.git.wroteNote || !slices.Equal(l.git.note.StepsRun, []domain.StepName{"test", "lint"}) {
		t.Errorf("note written %v, steps %v", l.git.wroteNote, l.git.note.StepsRun)
	}
}

func TestLightSteps_AFailureNeverQueues(t *testing.T) {
	l := lightRigFor(t, "lint")
	l.kernel.outcomes["lint"] = domain.StepFail
	res, err := l.run(t)
	if err != nil || res.Outcome == domain.OutcomePassed {
		t.Fatalf("outcome %s, err %v", res.Outcome, err)
	}
	if l.queue.entered != 0 || slices.Contains(l.kernel.ran, "test") || l.git.wroteNote || res.QueuedMS != nil {
		t.Errorf("entered %d, ran %v, note %v, queued %v", l.queue.entered, l.kernel.ran, l.git.wroteNote, res.QueuedMS)
	}
}

func TestLightSteps_NoQueueOrNoneDeclaredChangesNothing(t *testing.T) {
	l := lightRigFor(t, "lint")
	l.r.GateQueue = nil
	if _, err := l.run(t); err != nil || !slices.Equal(l.kernel.ran, []domain.StepName{"test", "lint"}) {
		t.Errorf("without a queue: ran %v, %v", l.kernel.ran, err)
	}
	l = lightRigFor(t)
	if _, err := l.run(t); err != nil || l.queue.ranAtEnter != 0 {
		t.Errorf("none declared: entered after %d steps, %v", l.queue.ranAtEnter, err)
	}
}

func TestLightSteps_OnlyLightStepsEnterNoQueue(t *testing.T) {
	l := lightRigFor(t, "lint", "test")
	res, err := l.run(t)
	if err != nil || res.Outcome != domain.OutcomePassed || l.queue.entered != 0 || !l.git.wroteNote {
		t.Errorf("outcome %s, err %v, entered %d, note %v", res.Outcome, err, l.queue.entered, l.git.wroteNote)
	}
}

func TestLightSteps_ABrokenOrCancelledQueueMeansNoNote(t *testing.T) {
	for name, err := range map[string]error{
		"cancelled": context.Canceled,
		"ended":     &GateQueueEnded{How: "exit 9"},
		"unusable":  ErrGateQueueUnusable,
	} {
		t.Run(name, func(t *testing.T) {
			l := lightRigFor(t, "lint")
			l.queue.err = err
			res, got := l.run(t)
			if !errors.Is(got, err) || l.git.wroteNote || l.git.pushed || slices.Contains(l.kernel.ran, "test") {
				t.Errorf("err %v, note %v, pushed %v, ran %v", got, l.git.wroteNote, l.git.pushed, l.kernel.ran)
			}
			if res.Outcome == domain.OutcomePassed {
				t.Error("reported as passed")
			}
		})
	}
}

// The second half judges the commit and the configuration the first half
// judged, or nothing more is run.
func TestLightSteps_AreCheckedAgainAfterTheWait(t *testing.T) {
	gone := errors.New("the push is gone")
	for name, tc := range map[string]struct {
		during func(*lightRig)
		want   string
	}{
		"a new commit on the branch":  {func(l *lightRig) { l.git.head = "sha2" }, "branch moved"},
		"the configuration changed":   {func(l *lightRig) { l.cfg.Commands = map[string]string{"test": "true"} }, "configuration changed"},
		"the gate's worktree changed": {func(l *lightRig) { l.git.wt.headSHA = "other" }, "worktree changed"},
		"the push was withdrawn":      {func(l *lightRig) { l.r.Settings.StillWanted = func() error { return gone } }, "the push is gone"},
	} {
		t.Run(name, func(t *testing.T) {
			l := lightRigFor(t, "lint")
			l.r.GateQueue = duringQueue{l.queue, func() { tc.during(l) }}
			_, err := l.run(t)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
			if slices.Contains(l.kernel.ran, "test") || l.git.wroteNote || l.queue.released != 1 {
				t.Errorf("ran %v, note %v, released %d", l.kernel.ran, l.git.wroteNote, l.queue.released)
			}
		})
	}
}

// The wait between the halves is queued time, not time the checks took.
func TestLightSteps_TimesLeaveOutTheWait(t *testing.T) {
	l := lightRigFor(t, "lint")
	clock := time.Unix(0, 0).UTC()
	l.r.Now = func() time.Time { return clock }
	l.queue.clock, l.queue.wait = &clock, 30*time.Minute
	l.kernel.during = func(domain.StepName) { clock = clock.Add(10 * time.Second) }
	res, err := l.run(t)
	if err != nil {
		t.Fatal(err)
	}
	if res.QueuedMS == nil || *res.QueuedMS != (30*time.Minute).Milliseconds() {
		t.Errorf("queued = %v", res.QueuedMS)
	}
	if got := res.Timings.DurationMS; got != (20 * time.Second).Milliseconds() {
		t.Errorf("validation = %dms, want 20s", got)
	}
}

func TestLightSteps_SayWhenOneIsNoLongerLight(t *testing.T) {
	for took, warns := range map[time.Duration]bool{time.Minute: false, 3 * time.Minute: true} {
		l := lightRigFor(t, "lint")
		clock := time.Unix(0, 0).UTC()
		l.r.Now = func() time.Time { return clock }
		l.kernel.during = func(s domain.StepName) {
			if s == "lint" {
				clock = clock.Add(took)
			}
		}
		res, err := l.run(t)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Contains(strings.Join(res.Warnings, "\n"), "lint took 3m0s without a slot in the gate queue")
		if got != warns {
			t.Errorf("took %s: warnings %q", took, res.Warnings)
		}
	}
}

func TestLightSteps_SayWhyOneStillWaits(t *testing.T) {
	l := lightRigFor(t, "lint")
	l.cfg.Writes = []string{"lint"}
	res, err := l.run(t)
	if err != nil || l.queue.ranAtEnter != 0 {
		t.Fatalf("entered after %d steps, %v", l.queue.ranAtEnter, err)
	}
	if !strings.Contains(strings.Join(res.Warnings, "\n"), "lint is listed in light_steps but waits for the gate queue: it can change files") {
		t.Errorf("warnings %q", res.Warnings)
	}
}

// ADR 0016: the retry of a dropped push reuses the pass, with no step and no
// wait.
func TestLightSteps_AReusedPassWaitsForNothing(t *testing.T) {
	rig := newReuseRig(t)
	cfg := prePushCfg()
	cfg.LightSteps = []string{"lint"}
	rig.r.Configs = fakeConfigs{cfg: cfg}
	q := &fakeQueue{kernel: rig.kernel}
	rig.r.GateQueue = q
	rig.first(t)
	q.entered = 0
	if _, reused := rig.second(t); !reused || q.entered != 0 {
		t.Errorf("reused %v, entered the queue %d times", reused, q.entered)
	}
}
