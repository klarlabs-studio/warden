package application

import (
	"sync"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

// timingRecorder measures one run's validation phase: when each scheduled
// batch and each step started and finished (#432). It only observes — nothing
// the run decides reads it back — so a wrong clock can cost a figure, never a
// verdict.
//
// Steps in a parallel batch finish on the kernel's worker goroutines, so every
// method takes the lock.
type timingRecorder struct {
	mu      sync.Mutex
	now     func() time.Time
	plan    [][]domain.StepName
	batches []domain.BatchTiming
	spans   map[domain.StepName]*stepSpan
	first   time.Time
	last    time.Time
}

// stepSpan is what was observed of one step. A zero end means the step was
// launched but no finish was observed.
type stepSpan struct {
	start, end time.Time
	result     domain.StepResult
	hasResult  bool
}

func newTimingRecorder(now func() time.Time, plan [][]domain.StepName) *timingRecorder {
	return &timingRecorder{now: now, plan: plan, spans: map[domain.StepName]*stepSpan{}}
}

// batchStarted marks the start of a batch, before its setup, and returns it.
func (t *timingRecorder) batchStarted() time.Time {
	at := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.first.IsZero() {
		t.first = at
	}
	return at
}

// batchFinished records a batch's span. index is 1-based.
func (t *timingRecorder) batchFinished(index int, steps []domain.StepName, parallel bool, start time.Time) {
	end := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.last = end
	t.batches = append(t.batches, domain.BatchTiming{
		Index:      index,
		Steps:      append([]domain.StepName(nil), steps...),
		Parallel:   parallel,
		StartedAt:  domain.FormatTimingInstant(start),
		FinishedAt: domain.FormatTimingInstant(end),
		DurationMS: domain.DurationMillis(start, end),
	})
}

// started marks steps as launched now.
func (t *timingRecorder) started(steps ...domain.StepName) {
	at := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, s := range steps {
		t.spans[s] = &stepSpan{start: at}
	}
}

// ended marks a launched step as finished now. Its result may follow
// separately, once checks after the step have settled it.
func (t *timingRecorder) ended(step domain.StepName) {
	at := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if sp, ok := t.spans[step]; ok && sp.end.IsZero() {
		sp.end = at
	}
}

// settled records the step's final result, marking it finished now if no
// finish was observed earlier.
func (t *timingRecorder) settled(step domain.StepName, res domain.StepResult) {
	t.ended(step)
	t.mu.Lock()
	defer t.mu.Unlock()
	if sp, ok := t.spans[step]; ok {
		sp.result, sp.hasResult = res, true
	}
}

// timings projects what was observed into the run's RunTimings. Every planned
// step is listed in order; one that never launched is not_run with no times.
func (t *timingRecorder) timings() *domain.RunTimings {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := &domain.RunTimings{Batches: append([]domain.BatchTiming(nil), t.batches...)}
	if !t.first.IsZero() {
		out.StartedAt = domain.FormatTimingInstant(t.first)
		out.FinishedAt = domain.FormatTimingInstant(t.last)
		out.DurationMS = domain.DurationMillis(t.first, t.last)
	}
	for i, batch := range t.plan {
		for _, step := range batch {
			out.Steps = append(out.Steps, t.stepTiming(step, i+1))
		}
	}
	return out
}

func (t *timingRecorder) stepTiming(step domain.StepName, batch int) domain.StepTiming {
	st := domain.StepTiming{Step: step, Batch: batch, Status: domain.TimingNotRun}
	sp, ok := t.spans[step]
	if !ok || !sp.hasResult || sp.end.IsZero() {
		return st
	}
	d := domain.DurationMillis(sp.start, sp.end)
	st.Status = domain.TimingStatus(sp.result.Status)
	st.Outcome = sp.result.ObservedOutcome()
	st.StartedAt = domain.FormatTimingInstant(sp.start)
	st.FinishedAt = domain.FormatTimingInstant(sp.end)
	st.DurationMS = &d
	return st
}

// signTimings signs the record's timings with the record's key, after the
// record itself is signed. An unsigned record leaves its timings unsigned: the
// timings must not claim a signer the record does not have. A failure here is
// silent by design — timings are metadata, and losing their signature costs
// the figures their provenance, never the run its note.
func (r *Runner) signTimings(record *domain.RunRecord) {
	if r.Signer == nil || record.Timings == nil || !record.Signed() {
		return
	}
	payload, err := record.TimingsSigningPayload()
	if err != nil {
		return
	}
	sig, err := r.Signer.Sign(payload)
	if err != nil {
		return
	}
	record.Timings.Signature = sig
}
