package domain

import (
	"encoding/json"
	"time"
)

// TimingsSchema names the machine-readable timings document `warden run
// --timings-json` writes. Consumers (Kiln's per-job ledger) key on it; a change
// that is not purely additive gets a new version.
const TimingsSchema = "warden.timings/v1"

// TimingsSignatureContext prefixes the bytes a timings signature covers. It
// separates that signature's domain from the record's own: a record payload is
// a JSON object and can never begin with this string, so neither signature can
// be replayed as the other, even though both are made with the same key.
const TimingsSignatureContext = "warden-timings-v1\n"

// TimingStatus is what became of a step, as far as timing is concerned. It is
// the step's verdict, plus not_run for a planned step the run never reached.
type TimingStatus string

const (
	TimingPass          TimingStatus = TimingStatus(StepPass)
	TimingFail          TimingStatus = TimingStatus(StepFail)
	TimingNeedsApproval TimingStatus = TimingStatus(StepNeedsApproval)
	// TimingNotRun: the policy planned the step but the run ended first, an
	// earlier step having failed. Nothing was observed of it, so it carries no
	// times at all rather than a zero that would read as "ran instantly".
	TimingNotRun TimingStatus = "not_run"
	// TimingError: the step was running when the run ended in an
	// infrastructure error (a kernel failure, a lost engine). It is timed up
	// to the error and claims no verdict.
	TimingError TimingStatus = "error"
	// TimingAdvisory: an advisory step ran (Config.Advisory, ADR 0017). Its
	// result did not decide the gate, so the timings never call it a pass.
	TimingAdvisory TimingStatus = "advisory"
	// TimingTimedOut is a step warden stopped because its timeouts: budget ran
	// out (ADR 0019). The step failed, as before; the timings say why. A tool's
	// own time limit is a plain non-zero exit to warden and stays fail.
	TimingTimedOut TimingStatus = "timed_out"
)

// TimingsOutcomeError is the outcome a timings report gives a run that ended
// in an infrastructure error rather than a verdict. The Run aggregate never
// takes this value; it exists only in the report.
const TimingsOutcomeError Outcome = "error"

// StepTiming is the wall-clock span of one step, from the moment warden
// launched it to the moment its result came back. Any wait inside the step (a
// lock, a container pull) is part of its duration; batch setup is not.
type StepTiming struct {
	Step StepName `json:"step"`
	// Batch is the 1-based index of the scheduled batch the step ran in.
	Batch  int          `json:"batch"`
	Status TimingStatus `json:"status"`
	// Outcome says whether the step executed, or passed without doing its work
	// (cached, predicted, skipped). Empty for a step that did not run.
	Outcome    StepOutcome `json:"outcome,omitempty"`
	StartedAt  string      `json:"started_at,omitempty"`
	FinishedAt string      `json:"finished_at,omitempty"`
	// DurationMS is nil only for a step that did not run. Zero is a real
	// measurement (a cache hit).
	DurationMS *int64 `json:"duration_ms,omitempty"`
}

// BatchTiming is the span of one scheduled batch, including its setup
// (workspace selection, isolation clones). A parallel batch's duration is what
// its steps cost the run together; the sum of their own durations is not.
type BatchTiming struct {
	Index      int        `json:"index"`
	Steps      []StepName `json:"steps"`
	Parallel   bool       `json:"parallel"`
	StartedAt  string     `json:"started_at"`
	FinishedAt string     `json:"finished_at"`
	DurationMS int64      `json:"duration_ms"`
}

// RunTimings is how long a run's validation took, step by step and batch by
// batch (#432). It is metadata about the run, never part of its verdict.
//
// In a note it sits OUTSIDE the record's SigningPayload, for the same reason
// CarriedOriginal does: a field inside the payload changes the bytes every
// older warden signs over, and that warden would then report every new note as
// a signature that does not verify. It carries its own signature instead, by
// the record's key, over TimingsSigningPayload — which binds it to the record
// it was written with. An older warden drops it and verifies exactly what it
// always did.
type RunTimings struct {
	// StartedAt, FinishedAt and DurationMS span the whole validation phase:
	// first batch launched to last batch finished.
	StartedAt  string        `json:"started_at"`
	FinishedAt string        `json:"finished_at"`
	DurationMS int64         `json:"duration_ms"`
	Batches    []BatchTiming `json:"batches"`
	// Steps lists every step the policy planned, in order, including those
	// the run never reached.
	Steps []StepTiming `json:"steps"`
	// Signature is by the record's key over TimingsSigningPayload. Empty when
	// the record is unsigned.
	Signature string `json:"signature,omitempty"`
}

// TimingsReport is the document `warden run --timings-json` writes: the run's
// timings with enough context to file them, for a passing run and a failing
// one alike (a failing run writes no note).
type TimingsReport struct {
	Schema  string  `json:"schema"`
	RunID   string  `json:"run_id"`
	Hook    Hook    `json:"hook"`
	Outcome Outcome `json:"outcome"`
	// CommitSHA is the commit the run's note attests, when it wrote one.
	CommitSHA string      `json:"commit_sha,omitempty"`
	Timings   *RunTimings `json:"timings"`
	// QueuedMS is how long the gate waited for the user's gate prefix before
	// its steps started (#542). It is not part of Timings (validation), and
	// never in a note. Absent when there was no prefix: additive, so v1.
	QueuedMS *int64 `json:"queued_ms,omitempty"`
}

// FormatTimingInstant renders an instant in UTC with millisecond precision,
// the resolution every duration here is recorded at.
func FormatTimingInstant(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z07:00")
}

// DurationMillis is end-start in whole milliseconds, clamped at zero: a wall
// clock stepped backwards mid-run must not produce a negative duration.
func DurationMillis(start, end time.Time) int64 {
	d := end.Sub(start)
	if d < 0 {
		return 0
	}
	return d.Milliseconds()
}

// timingsBinding is what a timings signature covers: the timings, and the
// identity of the record they belong to.
type timingsBinding struct {
	RunID             string     `json:"run_id"`
	CommitSHA         string     `json:"commit_sha"`
	EvidenceChainRoot string     `json:"evidence_chain_root"`
	PublicKey         string     `json:"public_key"`
	Algorithm         string     `json:"algorithm"`
	Timings           RunTimings `json:"timings"`
}

// TimingsSigningPayload is the byte string a timings signature covers: the
// context string, then the timings (signature cleared) bound to the record's
// run, commit, evidence root and key. Binding them stops a timings block being
// lifted onto another run's note. Nil timings have no payload.
func (r RunRecord) TimingsSigningPayload() ([]byte, error) {
	if r.Timings == nil {
		return nil, nil
	}
	t := *r.Timings
	t.Signature = ""
	body, err := json.Marshal(timingsBinding{
		RunID:             r.RunID,
		CommitSHA:         r.CommitSHA,
		EvidenceChainRoot: r.EvidenceChainRoot,
		PublicKey:         r.PublicKey,
		Algorithm:         r.Algorithm,
		Timings:           t,
	})
	if err != nil {
		return nil, err
	}
	return append([]byte(TimingsSignatureContext), body...), nil
}

// TimingsSigned reports whether the record's timings carry a valid signature
// by the record's own key. It says nothing about the record itself — a
// verifier decides that from VerifySignature and Attests, which timings never
// affect.
func (r RunRecord) TimingsSigned() bool {
	if r.Timings == nil || r.Timings.Signature == "" || r.PublicKey == "" {
		return false
	}
	payload, err := r.TimingsSigningPayload()
	if err != nil {
		return false
	}
	return verifyBy(r.Algorithm, r.PublicKey, r.Timings.Signature, payload)
}
