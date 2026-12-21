package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

// sigDefectReport is a push whose tip note was edited after it was signed
// (ADR 0014 row 2), so the commit its span claims is cover-refused (row 9),
// above a verified anchor. The branch was never pushed by name, which must
// not turn the cover-refused commit into "unpushed": it went through the gate.
func sigDefectReport() domain.AuditReport {
	day := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC).Format(time.RFC3339)
	return domain.AuditReport{Branch: "main", Adoption: "adopt000000000", Commits: []domain.CommitStatus{
		{SHA: "tip000000000001", Date: day, Subject: "push tip", HasNote: true, RunID: "run_tip",
			Steps: []domain.StepName{"test"}, NoteDefect: domain.DefectSignatureInvalid},
		{SHA: "mid000000000002", Date: day, Subject: "inside the push", NoRemoteRef: true,
			CoverRefusedBy: "tip000000000001", CoverRefusedWhy: domain.DefectSignatureInvalid},
		{SHA: "anc000000000003", Date: day, Subject: "anchor", HasNote: true, ChainIntact: true, RunID: "run_anc", Steps: []domain.StepName{"test"}},
	}}
}

func TestSignatureDefect_DoctorAndAudit(t *testing.T) {
	r := sigDefectReport()
	if got := r.Counts(); got.Verified != 1 || got.Defective != 1 || got.Unverified != 2 || got.Covered != 0 || got.Unknown != 0 {
		t.Fatalf("Counts = %+v, want 1 verified, 2 unverified (1 defective), nothing covered or unknown", got)
	}
	var doc bytes.Buffer
	printDoctor(&doc, r)
	for _, want := range []string{
		"SIGNATURE INVALID (note changed after it was signed, or forged)",
		"1 of them carry a note that does not hold",
		"✗ mid000000000",
		"UNVERIFIED (in the push span of tip000000000, whose note fails: signature does not verify)",
	} {
		if !strings.Contains(doc.String(), want) {
			t.Errorf("doctor missing %q:\n%s", want, doc.String())
		}
	}
	if strings.Contains(doc.String(), "UNPUSHED") || strings.Contains(doc.String(), "covered by the gated push") {
		t.Errorf("a cover-refused commit is neither unpushed nor covered:\n%s", doc.String())
	}

	var text bytes.Buffer
	printAuditText(&text, r)
	if !strings.Contains(text.String(), "UNVERIFIED (in the push span of tip000000000, whose note fails") {
		t.Errorf("audit text:\n%s", text.String())
	}
	var md bytes.Buffer
	printAuditMarkdown(&md, r)
	for _, want := range []string{"unverified (signature does not verify)", "unverified (in the push span of tip000000000"} {
		if !strings.Contains(md.String(), want) {
			t.Errorf("audit markdown missing %q:\n%s", want, md.String())
		}
	}
	var js, errb bytes.Buffer
	if code := printAuditJSON(&js, &errb, r); code != 0 {
		t.Fatal(errb.String())
	}
	var exp auditExport
	if err := json.Unmarshal(js.Bytes(), &exp); err != nil {
		t.Fatal(err)
	}
	if exp.Commits[0].Validated || exp.Commits[0].NoteDefect != domain.DefectSignatureInvalid {
		t.Errorf("tip export = %+v", exp.Commits[0])
	}
	if exp.Commits[1].Validated || exp.Commits[1].CoverRefusedBy != "tip000000000001" || exp.Commits[1].CoverRefusedWhy != domain.DefectSignatureInvalid {
		t.Errorf("mid export = %+v", exp.Commits[1])
	}
}

// Both commits are exceptions with their own reasons and a fix; neither is
// filed as outside the control.
func TestSignatureDefect_Evidence(t *testing.T) {
	ev := domain.NewEvidence(sigDefectReport(), domain.EvidenceOptions{Tool: "warden test", Repository: "/repo"})
	var js, errb bytes.Buffer
	if code := printEvidenceJSON(&js, &errb, ev); code != 0 {
		t.Fatal(errb.String())
	}
	var doc evidenceJSON
	if err := json.Unmarshal(js.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Summary.Exceptions != 2 || doc.Summary.Outside != 0 {
		t.Errorf("summary = %+v, want 2 exceptions and none outside the control", doc.Summary)
	}
	if doc.Population[1].State != "exception" {
		t.Errorf("mid state = %q, want exception", doc.Population[1].State)
	}
	reasons := map[string]exceptionJSON{}
	for _, x := range doc.Exceptions {
		reasons[x.SHA] = x
	}
	if x := reasons["tip000000000001"]; !strings.Contains(x.Reason, "signature does not verify") || !strings.Contains(x.Remediation, "run the gate on tip000000000") {
		t.Errorf("tip exception = %+v", x)
	}
	if x := reasons["mid000000000002"]; !strings.Contains(x.Reason, "span of tip000000000") || !strings.Contains(x.Remediation, "run the gate on mid000000000") {
		t.Errorf("mid exception = %+v", x)
	}
}

// axi's doctor/audit report names the defect and the refused cover per commit.
func TestSignatureDefect_Axi(t *testing.T) {
	var out, errb bytes.Buffer
	report := func(string) (domain.AuditReport, error) { return sigDefectReport(), nil }
	if code := axiAuditReport(report, nil, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	for _, want := range []string{"signature does not verify", "cover_refused_by", "tip000000000001", "unverified: 2"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("axi audit missing %q:\n%s", want, out.String())
		}
	}
}
