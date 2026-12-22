package mcpserver

import (
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// ADR 0013 §5: the MCP tools read the same verdict as verify and doctor.
func TestRecheckRefusedReachesMCPOutputs(t *testing.T) {
	why := []string{"its recheck base x is not c's trusted base y"}
	v := newVerifyOutput("c", ProvenanceRecord{RecheckRefused: why})
	if len(v.RecheckRefused) != 1 || v.RecheckRefused[0] != why[0] {
		t.Errorf("verify output RecheckRefused = %q", v.RecheckRefused)
	}
	a := newAuditOutput(domain.AuditReport{Commits: []domain.CommitStatus{{SHA: "c", HasNote: true, ChainIntact: true, RecheckRefused: why}}})
	if len(a.Commits) != 1 || len(a.Commits[0].RecheckRefused) != 1 {
		t.Errorf("audit output = %+v", a.Commits)
	}
}

// ADR 0014 rows 2 and 9 reach the MCP audit output: the tip's defect and the
// refused cover are named, not left for an agent to infer from chain_intact.
func TestSignatureDefectReachesMCPOutputs(t *testing.T) {
	a := newAuditOutput(domain.AuditReport{Commits: []domain.CommitStatus{
		{SHA: "tip", HasNote: true, NoteDefect: domain.DefectSignatureInvalid},
		{SHA: "mid", CoverRefusedBy: "tip", CoverRefusedWhy: domain.DefectSignatureInvalid},
	}})
	if a.Commits[0].NoteDefect != domain.DefectSignatureInvalid {
		t.Errorf("tip = %+v", a.Commits[0])
	}
	if a.Commits[1].CoverRefusedBy != "tip" || a.Commits[1].CoverRefusedWhy != domain.DefectSignatureInvalid {
		t.Errorf("mid = %+v", a.Commits[1])
	}
	if a.Unverified != 2 || a.Defective != 1 || a.Covered != 0 {
		t.Errorf("counts = %+v", a)
	}
}

// ADR 0014 §7: the MCP audit output names the trust anchor per report.
func TestTrustAnchorReachesMCPOutputs(t *testing.T) {
	a := newAuditOutput(domain.AuditReport{Anchor: domain.TrustAnchor{Source: domain.AnchorPins, Keys: []string{"k"}}})
	if a.TrustAnchor != "pins" || a.AnchorKeys != 1 {
		t.Errorf("trust anchor = %q/%d, want pins/1", a.TrustAnchor, a.AnchorKeys)
	}
	if b := newAuditOutput(domain.AuditReport{}); b.TrustAnchor != "none" {
		t.Errorf("no anchor = %q, want none", b.TrustAnchor)
	}
}
