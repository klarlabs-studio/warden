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
