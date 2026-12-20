package domain

import (
	"crypto/ed25519"
	"encoding/json"
	"strings"
	"testing"
)

// ADR 0013 §4: a rechecked note's own fields are inside the signed payload.
func recheckedRecord() RunRecord {
	return RunRecord{
		RunID:             "run_recheck",
		CommitSHA:         "c0ffee",
		ReattestedFrom:    "beef",
		StepsRun:          []StepName{"credentials", "security-scan"},
		Agent:             map[StepName]string{},
		EvidenceChainRoot: "h0",
		Evidence:          []EvidenceEntry{{Hash: "h0"}, {Hash: "h1", PreviousHash: "h0"}},
		Rechecked:         []StepName{"credentials", "security-scan"},
		RecheckBase:       "base",
		SourceNote:        "blob",
		RecheckScope:      &Fingerprint{WardenVersion: "v1", Policy: "p", Platform: "linux/amd64", Runner: "kiln", OperatorConfig: "sha256:op"},
	}
}

func TestRecheckFields_AreInsideTheSignature(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*RunRecord){
		"rechecked":     func(r *RunRecord) { r.Rechecked = r.Rechecked[:1] },
		"recheck_base":  func(r *RunRecord) { r.RecheckBase = "other" },
		"source_note":   func(r *RunRecord) { r.SourceNote = "other" },
		"recheck_scope": func(r *RunRecord) { r.RecheckScope.Runner = "laptop" },
		"operator_config": func(r *RunRecord) {
			r.RecheckScope.OperatorConfig = "sha256:other"
		},
	} {
		rec := recheckedRecord()
		signRecord(t, &rec, pub, priv)
		if !rec.VerifySignature() {
			t.Fatalf("%s: fixture does not verify", name)
		}
		scope := *rec.RecheckScope
		rec.RecheckScope = &scope
		mutate(&rec)
		if rec.VerifySignature() {
			t.Errorf("changing %s after signing still verifies", name)
		}
	}
}

// ADR 0013 §6: an older warden drops each field on unmarshal, recomputes a
// different payload, and fails the signature.
func TestRecheckFields_DroppedByAnOlderWardenFailTheSignature(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := recheckedRecord()
	signRecord(t, &rec, pub, priv)
	for _, field := range []string{"rechecked", "recheck_base", "source_note", "recheck_scope"} {
		raw, _ := json.Marshal(rec)
		var m map[string]json.RawMessage
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		if _, ok := m[field]; !ok {
			t.Fatalf("the note has no %q field", field)
		}
		delete(m, field)
		raw, _ = json.Marshal(m)
		var old RunRecord
		if err := json.Unmarshal(raw, &old); err != nil {
			t.Fatal(err)
		}
		if old.VerifySignature() {
			t.Errorf("without %s the signature still verifies", field)
		}
	}
}

// A note without them is byte-identical to one written before they existed.
func TestRecheckFields_AbsentLeaveThePayloadUnchanged(t *testing.T) {
	rec := recheckedRecord()
	rec.Rechecked, rec.RecheckBase, rec.SourceNote, rec.RecheckScope = nil, "", "", nil
	payload, err := rec.SigningPayload()
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"rechecked", "recheck_base", "source_note", "recheck_scope"} {
		if strings.Contains(string(payload), `"`+key+`"`) {
			t.Errorf("payload names %q though it is unset:\n%s", key, payload)
		}
	}
	if !rec.IsPlainReattest() || recheckedRecord().IsPlainReattest() {
		t.Error("IsPlainReattest must tell a rechecked note from a relocation")
	}
}

// ADR 0013 §2: the fingerprint binds the operator's global configuration.
func TestFingerprint_OperatorConfig(t *testing.T) {
	a := Fingerprint{WardenVersion: "v", Policy: "p", Platform: "x", OperatorConfig: "sha256:a"}
	b := a
	b.OperatorConfig = "sha256:b"
	if got := a.Mismatches(b); len(got) != 1 || got[0] != "operator configuration" {
		t.Errorf("Mismatches = %v, want [operator configuration]", got)
	}
	raw, _ := json.Marshal(Fingerprint{WardenVersion: "v"})
	if strings.Contains(string(raw), "operator_config") {
		t.Errorf("an unset operator configuration must not change a fingerprint's bytes: %s", raw)
	}
}

// A refused rechecked note is unverified in the tally, so evidence must list
// it as an exception and fold it into the digest: one fact, one
// classification. Unset, nothing changes.
func TestEvidence_RecheckRefusedIsAnException(t *testing.T) {
	plain := Evidence{Population: []CommitStatus{{SHA: "a", HasNote: true, ChainIntact: true}}}
	refused := Evidence{Population: []CommitStatus{{SHA: "a", HasNote: true, ChainIntact: true,
		RecheckRefused: []string{"its recheck base x is not a's trusted base y"}}}}
	if refused.Digest() == plain.Digest() {
		t.Error("a refused rechecked note must change the digest")
	}
	ex := refused.Exceptions()
	if len(ex) != 1 || !strings.Contains(ex[0].Reason, "recheck-refused") || !strings.Contains(ex[0].Reason, "recheck base") {
		t.Fatalf("exceptions = %+v, want the commit, named recheck-refused with its reason", ex)
	}
	if len(plain.Exceptions()) != 0 {
		t.Error("a sound note is no exception")
	}
	if got := (AuditReport{Commits: refused.Population}).Counts(); got.Unverified != 1 {
		t.Errorf("tally %+v: the exception and the tally must agree", got)
	}
}
