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
