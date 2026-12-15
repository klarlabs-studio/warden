package domain

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// signedRecordWithTimings builds a record signed the way the runner signs one:
// the record first, then its timings under the same key.
func signedRecordWithTimings(t *testing.T) (RunRecord, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := RunRecord{
		RunID:     "run-1",
		CommitSHA: "abc123",
		Evidence: []EvidenceEntry{
			{Kind: "step", Hash: "h1"},
			{Kind: "step", Hash: "h2", PreviousHash: "h1"},
		},
		EvidenceChainRoot: "h1",
		PublicKey:         b64(pub),
		// Attached BEFORE the record is signed, as the runner does, so a
		// payload that wrongly included them would be caught below.
		Timings: sampleTimings(),
	}
	payload, err := rec.SigningPayload()
	if err != nil {
		t.Fatal(err)
	}
	rec.Signature = b64(ed25519.Sign(priv, payload))
	tp, err := rec.TimingsSigningPayload()
	if err != nil {
		t.Fatal(err)
	}
	rec.Timings.Signature = b64(ed25519.Sign(priv, tp))
	return rec, priv
}

func sampleTimings() *RunTimings {
	t0 := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	return &RunTimings{
		StartedAt:  FormatTimingInstant(t0),
		FinishedAt: FormatTimingInstant(t0.Add(3 * time.Second)),
		DurationMS: 3000,
		Batches: []BatchTiming{
			{Index: 1, Steps: []StepName{"rebase"}, StartedAt: FormatTimingInstant(t0), FinishedAt: FormatTimingInstant(t0.Add(time.Second)), DurationMS: 1000},
			{Index: 2, Steps: []StepName{"test", "lint"}, Parallel: true, StartedAt: FormatTimingInstant(t0.Add(time.Second)), FinishedAt: FormatTimingInstant(t0.Add(3 * time.Second)), DurationMS: 2000},
		},
		Steps: []StepTiming{
			{Step: "rebase", Batch: 1, Status: TimingPass, Outcome: StepExecuted, DurationMS: ms(1000)},
			{Step: "test", Batch: 2, Status: TimingPass, Outcome: StepExecuted, DurationMS: ms(2000)},
			{Step: "lint", Batch: 2, Status: TimingPass, Outcome: StepCached, DurationMS: ms(1)},
		},
	}
}

func ms(v int64) *int64 { return &v }

// Timings are metadata. They must not enter the payload the record's signature
// covers: an older warden drops the unknown field, recomputes the payload, and
// would otherwise report every new note as "signature does not verify".
func TestSigningPayload_ExcludesTimings(t *testing.T) {
	rec := RunRecord{RunID: "run-1", CommitSHA: "abc123", PublicKey: "key"}
	without, err := rec.SigningPayload()
	if err != nil {
		t.Fatal(err)
	}
	rec.Timings = sampleTimings()
	with, err := rec.SigningPayload()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(with, without) {
		t.Fatalf("timings changed the signing payload:\nwithout: %s\nwith:    %s", without, with)
	}
}

// An older verifier knows nothing of timings. Simulate one exactly: take the
// note as written, drop the field it does not know, and verify what is left.
func TestTimings_OlderVerifierStillVerifiesTheNote(t *testing.T) {
	rec, _ := signedRecordWithTimings(t)
	note, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(note), `"timings"`) {
		t.Fatalf("the note must carry its timings: %s", note)
	}
	var generic map[string]json.RawMessage
	if err := json.Unmarshal(note, &generic); err != nil {
		t.Fatal(err)
	}
	delete(generic, "timings")
	stripped, err := json.Marshal(generic)
	if err != nil {
		t.Fatal(err)
	}
	var old RunRecord
	if err := json.Unmarshal(stripped, &old); err != nil {
		t.Fatal(err)
	}
	if !old.VerifySignature() || !old.Attests("abc123") {
		t.Fatal("a note with timings must verify for a warden that does not know them")
	}
}

func TestTimings_SignatureVerifiesUnderTheRecordKey(t *testing.T) {
	rec, _ := signedRecordWithTimings(t)
	if !rec.TimingsSigned() {
		t.Fatal("timings signed with the record's key must verify")
	}
	// And they survive the round trip through the note.
	note, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	var back RunRecord
	if err := json.Unmarshal(note, &back); err != nil {
		t.Fatal(err)
	}
	if !back.TimingsSigned() {
		t.Fatal("timings must still verify after the note round-trips")
	}
}

// Durations never decide pass or fail: an edited duration voids the timings'
// own signature and nothing else.
func TestTimings_TamperedDurationVoidsOnlyTheTimings(t *testing.T) {
	rec, _ := signedRecordWithTimings(t)
	*rec.Timings.Steps[1].DurationMS = 1
	if rec.TimingsSigned() {
		t.Fatal("an edited duration must not verify")
	}
	if !rec.VerifySignature() || !rec.Attests("abc123") {
		t.Fatal("timings must never change whether the record verifies")
	}
}

// Timings are bound to their record: a block lifted from another run's note
// does not verify on this one, even under the same key.
func TestTimings_TransplantedTimingsDoNotVerify(t *testing.T) {
	rec, priv := signedRecordWithTimings(t)
	other := rec
	other.RunID = "run-2"
	other.CommitSHA = "def456"
	other.Signature = ""
	p, err := other.SigningPayload()
	if err != nil {
		t.Fatal(err)
	}
	other.Signature = b64(ed25519.Sign(priv, p))
	other.Timings = rec.Timings // same block, same key, different record
	if other.TimingsSigned() {
		t.Fatal("timings signed for run-1 must not verify on run-2")
	}
}

// The timings payload is domain-separated, so a timings signature can never be
// mistaken for (or replayed as) a record signature, and vice versa.
func TestTimingsSigningPayload_IsDomainSeparated(t *testing.T) {
	rec, _ := signedRecordWithTimings(t)
	tp, err := rec.TimingsSigningPayload()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(tp, []byte(TimingsSignatureContext)) {
		t.Fatalf("timings payload must start with its context string, got %q", tp[:20])
	}
	forged := rec
	forged.Signature = rec.Timings.Signature
	if forged.VerifySignature() {
		t.Fatal("a timings signature must not verify as a record signature")
	}
	// The signature over the timings excludes the signature itself.
	again := *rec.Timings
	again.Signature = "something else"
	rec2 := rec
	rec2.Timings = &again
	tp2, err := rec2.TimingsSigningPayload()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(tp, tp2) {
		t.Fatal("the timings payload must not cover the timings signature")
	}
}

func TestTimings_UnsignedOrAbsentIsNotSigned(t *testing.T) {
	rec, _ := signedRecordWithTimings(t)
	rec.Timings.Signature = ""
	if rec.TimingsSigned() {
		t.Fatal("unsigned timings must not report signed")
	}
	rec.Timings = nil
	if rec.TimingsSigned() {
		t.Fatal("absent timings must not report signed")
	}
	unsignedRecord := RunRecord{RunID: "r", Timings: sampleTimings()}
	unsignedRecord.Timings.Signature = "AAAA"
	if unsignedRecord.TimingsSigned() {
		t.Fatal("timings on a record with no key must not report signed")
	}
}

// A note without timings is byte-identical to one written before the field
// existed.
func TestTimings_AbsentLeavesTheNoteUnchanged(t *testing.T) {
	b, err := json.Marshal(RunRecord{RunID: "r"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "timings") {
		t.Fatalf("a record without timings must not mention them: %s", b)
	}
}

func TestDurationMillis_NeverNegative(t *testing.T) {
	t0 := time.Now()
	if got := DurationMillis(t0, t0.Add(-time.Second)); got != 0 {
		t.Fatalf("a clock that ran backwards must clamp to 0, got %d", got)
	}
	if got := DurationMillis(t0, t0.Add(1500*time.Millisecond)); got != 1500 {
		t.Fatalf("got %d, want 1500", got)
	}
}
