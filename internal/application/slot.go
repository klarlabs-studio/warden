package application

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

// lightStepLimit is how long a step may run ahead of the gate queue before
// warden says that it may not be light any more (ADR 0026).
const lightStepLimit = 2 * time.Minute

// slotGate is a run's schedule with the point at which it enters the gate
// queue: before batch at. at == len(batches) means never.
type slotGate struct {
	batches [][]domain.StepName
	at      int
	enter   func() error
	// release lets the queue's slot go, once enter has one.
	release func()
}

// leave lets the slot go, if the run ever had one. Calling it again does
// nothing: the release itself acts once.
func (g *slotGate) leave() {
	if g.release != nil {
		g.release()
	}
}

// slotSchedule orders a pre-push run: the light steps first, the queue, then
// the rest. Without a queue, or a step that may go first, it is the policy's
// own schedule with the queue in front.
func slotSchedule(resolved domain.ResolvedPolicy, queued bool) (gate *slotGate, light []domain.StepName, held []domain.HeldStep) {
	if !queued || len(resolved.LightSteps) == 0 {
		return &slotGate{batches: resolved.Batches()}, nil, nil
	}
	first, rest, held := resolved.SlotSplit()
	before, after := resolved, resolved
	before.Steps, after.Steps = first, rest
	gate = &slotGate{batches: before.Batches()}
	gate.at = len(gate.batches)
	gate.batches = append(gate.batches, after.Batches()...)
	return gate, first, held
}

// gateMark is what the first half of a run judged, to compare after the wait.
type gateMark struct {
	tip, head, config string
	dirty             bool
}

func (r *Runner) markGate(tip string, wt Worktree, cfg domain.Config) (gateMark, error) {
	head, err := wt.HeadSHA()
	if err != nil {
		return gateMark{}, err
	}
	dirty, err := wt.TrackedDirty()
	if err != nil {
		return gateMark{}, err
	}
	digest, err := domain.DigestJSON(cfg)
	return gateMark{tip: tip, head: head, config: digest, dirty: dirty}, err
}

// unchangedSince reports why the second half would not judge what the first
// did: the push is gone, or the branch, the gate's worktree or the
// configuration changed while the gate waited.
func (r *Runner) unchangedSince(m gateMark, wt Worktree) error {
	if err := r.stillWanted(); err != nil {
		return err
	}
	tip, err := r.tip()
	if err != nil {
		return err
	}
	if tip != m.tip {
		return fmt.Errorf("%w: it moved from %s to %s while the gate waited", ErrBranchMoved, short12(m.tip), short12(tip))
	}
	cfg, err := r.loadConfig()
	if err != nil {
		return fmt.Errorf("the configuration changed while the gate waited: %w", err)
	}
	now, err := r.markGate(tip, wt, cfg)
	switch {
	case err != nil:
		return err
	case now.head != m.head || now.dirty != m.dirty:
		return errors.New("the gate's worktree changed while it waited")
	case now.config != m.config:
		return errors.New("the configuration changed while the gate waited")
	}
	return nil
}

// warnSlowLightSteps says which step run ahead of the queue took too long to
// be called light.
func warnSlowLightSteps(run *domain.Run, light []domain.StepName) {
	tm := run.Timings()
	if tm == nil {
		return
	}
	for _, st := range tm.Steps {
		if st.DurationMS == nil || !slices.Contains(light, st.Step) {
			continue
		}
		if took := time.Duration(*st.DurationMS) * time.Millisecond; took > lightStepLimit {
			run.Warn(fmt.Sprintf("%s took %s without a slot in the gate queue: it may no longer be light; take it out of light_steps",
				st.Step, took.Round(time.Second)))
		}
	}
}
