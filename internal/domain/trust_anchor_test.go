package domain

import (
	"crypto/ed25519"
	"testing"
)

// SignedValidlyByAny is the pair ADR 0014 §1 means by "signed by an anchored
// key": the signature verifies AND the key is anchored. A fingerprint match
// next to a signature that does not verify is not it.
func TestRunRecord_SignedValidlyByAny(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	r := RunRecord{RunID: "run_1", CommitSHA: "abc", StepsRun: []StepName{"test"},
		EvidenceChainRoot: "h1", Evidence: []EvidenceEntry{{Hash: "h1"}, {Hash: "h2", PreviousHash: "h1"}}}
	signRecord(t, &r, pub, priv)
	fp := r.SignerFingerprint()
	if !r.SignedValidlyByAny([]string{fp}) {
		t.Fatal("a valid signature by an anchored key must count")
	}
	if r.SignedValidlyByAny([]string{"SHA256:someoneelse"}) {
		t.Error("a valid signature by a key outside the anchor must not count")
	}
	edited := r
	edited.RunID = "edited"
	if !edited.SignedByAny([]string{fp}) || edited.SignedValidlyByAny([]string{fp}) {
		t.Error("an anchored fingerprint next to a signature that does not verify must not count")
	}
	if (RunRecord{}).SignedValidlyByAny([]string{fp}) {
		t.Error("an unsigned record is not signed by anyone")
	}
}

// Row 3: an intact note whose signer is outside the anchor is unverified, not
// defective: nothing in it is broken, it is just not evidence under this anchor.
func TestCounts_SignerRefusedIsUnverifiedNotDefective(t *testing.T) {
	c := CommitStatus{SHA: "a", HasNote: true, ChainIntact: true, SignerRefused: "signed by a key outside the roster (SHA256:x)",
		NotRechecked: []StepName{"lint"}, Affected: true}
	if got := (AuditReport{Commits: []CommitStatus{c}}).Counts(); got != (Tally{Unverified: 1}) {
		t.Errorf("Counts = %+v, want Unverified only: row 3 precedes rows 5 and 6", got)
	}
}

// Row 12: under an anchor, a gap whose tree was gated only under an
// unanchored key is unverified, not unattributable. Without one it stays
// unattributable (#488). Rows 10 outrank it either way.
func TestCommitStatus_UntrustedSourceUnderAnAnchor(t *testing.T) {
	judged := CommitStatus{SHA: "a", UntrustedSourceFrom: "src", UntrustedSigner: "FP", SignersJudged: true}
	if !judged.GatedUntrusted() || judged.Unattributable() || judged.Bypassed() {
		t.Errorf("under an anchor it is row 12: %+v", judged)
	}
	if got := (AuditReport{Commits: []CommitStatus{judged}}).Counts(); got != (Tally{Unverified: 1}) {
		t.Errorf("Counts = %+v, want Unverified", got)
	}
	unjudged := judged
	unjudged.SignersJudged = false
	if unjudged.GatedUntrusted() || !unjudged.Unattributable() {
		t.Errorf("without an anchor it stays unattributable: %+v", unjudged)
	}
	preSpan := judged
	preSpan.PreSpanProvenance = true
	if preSpan.GatedUntrusted() || !preSpan.Unattributable() {
		t.Errorf("pre-span provenance (row 10) outranks row 12: %+v", preSpan)
	}
}
