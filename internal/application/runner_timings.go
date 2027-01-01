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
	// wait is a wait for the gate queue no batch has followed yet; idle is
	// the waits between batches, which are not time the checks took.
	wait, idle time.Duration
}

// stepSpan is what was observed of one step. A zero end means the step was
// launched but no finish was observed.
type stepSpan struct {
	start, end time.Time
	result     domain.StepResult
	hasResult  bool
	// interrupted: the run ended in an error while the step was in flight.
	interrupted bool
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

// waited records a wait for the gate queue that began at since.
func (t *timingRecorder) waited(since time.Time) {
	d := t.now().Sub(since)
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.first.IsZero() {
		t.wait = d
	}
}

// batchFinished records a batch's span. index is 1-based.
func (t *timingRecorder) batchFinished(index int, steps []domain.StepName, parallel bool, start time.Time) {
	end := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.last = end
	t.idle, t.wait = t.idle+t.wait, 0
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
	t.startedAt(t.now(), steps...)
}

// startedAt marks steps as launched at an earlier instant: when the work done
// on a step's behalf began before warden handed it to the kernel.
func (t *timingRecorder) startedAt(at time.Time, steps ...domain.StepName) {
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

// interrupt closes every step still in flight as interrupted, at now. Called
// when the run ends in an error, so the time spent up to it is not lost.
func (t *timingRecorder) interrupt() {
	at := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, sp := range t.spans {
		if sp.hasResult {
			continue
		}
		if sp.end.IsZero() {
			sp.end = at
		}
		sp.interrupted = true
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
		out.DurationMS = max(0, domain.DurationMillis(t.first, t.last)-t.idle.Milliseconds())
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
	if !ok || sp.end.IsZero() || (!sp.hasResult && !sp.interrupted) {
		return st
	}
	d := domain.DurationMillis(sp.start, sp.end)
	if sp.hasResult {
		st.Status = domain.TimingStatus(sp.result.Status)
		if st.Status == domain.TimingFail && sp.result.TimedOut {
			st.Status = domain.TimingTimedOut // ADR 0019: still a failure, named
		}
		st.Outcome = sp.result.ObservedOutcome()
		if st.Outcome == domain.StepAdvisory {
			st.Status = domain.TimingAdvisory
		}
	} else {
		st.Status = domain.TimingError
	}
	st.StartedAt = domain.FormatTimingInstant(sp.start)
	st.FinishedAt = domain.FormatTimingInstant(sp.end)
	st.DurationMS = &d
	return st
}

// signTimings signs the record's timings with the record's key, after the
// record itself is signed, and returns why it did not when it did not.
//
// An unsigned record leaves its timings unsigned and says nothing more: the
// timings must not claim a signer the record lacks, and the run already warns
// about the unsigned note.
//
// Only warden's own key signs them. It is an in-process ed25519 file key, so a
// second signature costs nothing. An SSH signer shells out to ssh-keygen, and
// a hardware (sk-*) key or a confirming agent wants a touch or a yes for EVERY
// signature: a second request would double the prompts on each push, and a
// missed one would stall the push until it timed out. So an SSH signer is
// asked once, for the record, and the timings stay unsigned — said in the
// output, never silently. Folding the timings into the record's one signature
// is not an option: that changes the payload older verifiers sign over (ADR
// 0009).
//
// Either way the cost is the timings' provenance, never the run or its note.
func (r *Runner) signTimings(record *domain.RunRecord) (unsigned string) {
	if r.Signer == nil || record.Timings == nil || !record.Signed() {
		return ""
	}
	if r.Signer.Algorithm() != domain.AlgorithmEd25519 {
		return "step timings in the note are unsigned: an SSH signer can need a touch or a confirmation for every signature, so warden asked it once, for the record (the record's signature is unaffected)"
	}
	payload, err := record.TimingsSigningPayload()
	if err == nil {
		var sig string
		if sig, err = r.Signer.Sign(payload); err == nil {
			record.Timings.Signature = sig
			return ""
		}
	}
	return "step timings in the note are unsigned: " + err.Error() + " (the record's signature is unaffected)"
}

// withRunIdentity gives a result the run's identity, timings and wait when the run
// ended in an error that dropped them: an infrastructure error is the run
// whose timings matter most, and it reaches no verdict to carry them.
func withRunIdentity(res *RunResult, run *domain.Run) {
	if run == nil {
		return
	}
	if res.RunID == "" {
		res.RunID = string(run.ID())
	}
	if res.Hook == "" {
		res.Hook = run.Hook()
	}
	if res.Timings == nil {
		res.Timings = run.Timings()
	}
	if res.QueuedMS == nil {
		res.QueuedMS = queuedMillis(run)
	}
}
