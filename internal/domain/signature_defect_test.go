package domain

import (
	"crypto/ed25519"
	"testing"
)

// ADR 0014 §2: a note whose signature is present but does not verify was
// edited after it was signed, or forged. `warden verify` has always refused
// it; doctor called it verified, because NewCommitStatus never looked at the
// signature. No trust anchor is needed to see it, so it is a defect in every
// repository. An UNSIGNED note makes no claim about a signer and stays
// verified without an anchor.
func TestNewCommitStatus_InvalidSignatureIsADefect(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	sound := func() *RunRecord {
		return &RunRecord{
			RunID:             "run_1",
			CommitSHA:         "abc",
			StepsRun:          []StepName{"test"},
			EvidenceChainRoot: "h1",
			Evidence:          []EvidenceEntry{{Hash: "h1"}, {Hash: "h2", PreviousHash: "h1"}},
		}
	}

	cases := []struct {
		name       string
		note       func() *RunRecord
		wantIntact bool
		wantDefect string
		want       Tally
	}{
		{
			name:       "validly signed",
			note:       func() *RunRecord { r := sound(); signRecord(t, r, pub, priv); return r },
			wantIntact: true,
			want:       Tally{Verified: 1},
		},
		{
			name:       "unsigned: no claim about a signer, so nothing to refuse",
			note:       sound,
			wantIntact: true,
			want:       Tally{Verified: 1},
		},
		{
			name: "signed, then edited",
			note: func() *RunRecord {
				r := sound()
				signRecord(t, r, pub, priv)
				r.StepsRun = append(r.StepsRun, "lint") // in the payload, so the signature breaks
				return r
			},
			wantDefect: DefectSignatureInvalid,
			want:       Tally{Defective: 1, Unverified: 1},
		},
		{
			name: "a signature with no public key to check it against",
			note: func() *RunRecord {
				r := sound()
				signRecord(t, r, pub, priv)
				r.PublicKey = ""
				return r
			},
			wantDefect: DefectSignatureInvalid,
			want:       Tally{Defective: 1, Unverified: 1},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			note := tc.note()
			if !note.Attests("abc") {
				t.Fatal("fixture: the note must attest the commit, or the signature is not what is judged")
			}
			cs := NewCommitStatus("abc", "a", "d", "s", note)
			if cs.ChainIntact != tc.wantIntact || cs.NoteDefect != tc.wantDefect {
				t.Errorf("ChainIntact=%v NoteDefect=%q, want %v %q", cs.ChainIntact, cs.NoteDefect, tc.wantIntact, tc.wantDefect)
			}
			if got := (AuditReport{Commits: []CommitStatus{cs}}).Counts(); got != tc.want {
				t.Errorf("Counts = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// The defect names a precise check, like the others, so a reader is told what
// failed rather than a generic "unverified".
func TestRunRecord_NoteDefect_OrdersSignatureAfterAttestation(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	r := RunRecord{CommitSHA: "abc", EvidenceChainRoot: "h1", Evidence: []EvidenceEntry{{Hash: "h1"}}}
	signRecord(t, &r, pub, priv)
	r.RunID = "edited"
	if got := r.NoteDefect("abc"); got != DefectSignatureInvalid {
		t.Errorf("NoteDefect = %q, want %q", got, DefectSignatureInvalid)
	}
	// An attestation defect outranks the signature: an unbound note is
	// reported as what a rebase leaves behind, whatever its signature says.
	if got := r.NoteDefect("other"); got != DefectUnbound {
		t.Errorf("NoteDefect(other) = %q, want %q", got, DefectUnbound)
	}
	if !r.Attests("abc") || r.Holds("abc") {
		t.Error("an edited signed note attests (chain and binding) but must not hold")
	}
}

// ADR 0014 row 9: a commit inside the span of a tip whose note does not hold
// (its signature does not verify) is neither covered nor a gap. It was pushed
// through the gate, so it is not a bypass; the span's only witness is a note
// that fails, so it is not covered either. It is Unverified, under its own
// reason, and outranks every gap state below it.
func TestCommitStatus_CoverRefusedIsUnverifiedNotBypassed(t *testing.T) {
	c := CommitStatus{SHA: "a", CoverRefusedBy: "tip", CoverRefusedWhy: DefectSignatureInvalid,
		ReattestableFrom: "pre", PreSpanProvenance: true, NoRemoteRef: true, UntrustedSourceFrom: "u"}
	if !c.CoverRefused() {
		t.Fatalf("a span whose tip note fails must read cover-refused: %+v", c)
	}
	if c.Covered() || c.Reattestable() || c.Unpushed() || c.Unattributable() || c.Bypassed() {
		t.Errorf("cover-refused outranks every gap state (row 9 before rows 10–13): %+v", c)
	}
	got := AuditReport{Commits: []CommitStatus{c}}.Counts()
	if got != (Tally{Unverified: 1}) {
		t.Errorf("Counts = %+v, want only Unverified (not Defective: the commit has no note)", got)
	}

	// A valid cover wins over a refused one (row 8 before row 9).
	both := CommitStatus{SHA: "b", CoveredBy: "good", CoverRefusedBy: "bad"}
	if !both.Covered() || both.CoverRefused() {
		t.Errorf("a span that holds covers the commit whatever another claims: %+v", both)
	}
}
