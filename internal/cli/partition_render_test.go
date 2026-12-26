package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// everyStateReport holds one commit in each state doctor distinguishes.
func everyStateReport() domain.AuditReport {
	return domain.AuditReport{Branch: "main", Adoption: "adopt000000000", Commits: []domain.CommitStatus{
		{SHA: "ver000000000001", Subject: "verified", HasNote: true, ChainIntact: true, RunID: "r1"},
		{SHA: "rrf000000000002", Subject: "recheck refused", HasNote: true, ChainIntact: true, RunID: "r2",
			RecheckRefused: []string{"its recheck base x is not y"}},
		{SHA: "cov000000000003", Subject: "covered", CoveredBy: "ver000000000001"},
		{SHA: "unp000000000004", Subject: "unpushed", NoRemoteRef: true},
		{SHA: "pre000000000005", Subject: "pre-span", PreSpanProvenance: true},
		{SHA: "unt000000000006", Subject: "untrusted source", UntrustedSourceFrom: "src000000000000", UntrustedSigner: "FP"},
		{SHA: "rea000000000007", Subject: "reattestable", ReattestableFrom: "src000000000000"},
		{SHA: "byp000000000008", Subject: "bypassed"},
		{SHA: "gun000000000010", Subject: "gated untrusted", UntrustedSourceFrom: "src000000000000", UntrustedSigner: "FP", SignersJudged: true},
		{SHA: "sgr000000000011", Subject: "signer refused", HasNote: true, ChainIntact: true, RunID: "r3", SignerRefused: "unsigned", SignersJudged: true},
		{SHA: "crf000000000009", Subject: "cover refused", NoRemoteRef: true,
			CoverRefusedBy: "tip000000000000", CoverRefusedWhy: domain.DefectSignatureInvalid},
	}}
}

// The evidence artifact must not export a recheck-refused commit as verified,
// nor record it as an observation that it passed the gate (#493).
func TestEvidence_RecheckRefusedIsAnExceptionEverywhere(t *testing.T) {
	ev := domain.NewEvidence(everyStateReport(), domain.EvidenceOptions{Tool: "warden test", Repository: "/repo"})
	var js, errb bytes.Buffer
	if code := printEvidenceJSON(&js, &errb, ev); code != 0 {
		t.Fatal(errb.String())
	}
	var doc evidenceJSON
	if err := json.Unmarshal(js.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	state := map[string]string{}
	for _, p := range doc.Population {
		state[p.Subject] = p.State
	}
	for subject, want := range map[string]string{
		"verified": "verified", "recheck refused": "exception", "covered": "covered",
		"unpushed": "outside_control", "pre-span": "outside_control", "reattestable": "exception", "bypassed": "exception", "cover refused": "exception",
		"gated untrusted": "exception", "signer refused": "exception",
	} {
		if state[subject] != want {
			t.Errorf("%s: state %q, want %q", subject, state[subject], want)
		}
	}
	var oscal bytes.Buffer
	if code := printEvidenceOSCAL(&oscal, &errb, ev); code != 0 {
		t.Fatal(errb.String())
	}
	if strings.Contains(oscal.String(), "Commit rrf000000000 (recheck refused) passed the configured gate") {
		t.Error("OSCAL records a recheck-refused commit as having passed the gate")
	}
	if !strings.Contains(oscal.String(), "Commit ver000000000 (verified) passed the configured gate") {
		t.Error("fixture: the verified commit must still be an observation")
	}
}

// audit text and markdown name each state as doctor does (#493): a covered
// commit is not "unverified", and a commit doctor calls unpushed or
// unattributable is not "no warden note".
func TestAudit_NamesEveryStateAsDoctorDoes(t *testing.T) {
	r := everyStateReport()
	var doc, text, md bytes.Buffer
	printDoctor(&doc, r)
	printAuditText(&text, r)
	printAuditMarkdown(&md, r)
	lines := func(out string) map[string]string {
		m := map[string]string{}
		for _, l := range strings.Split(out, "\n") {
			for _, c := range r.Commits {
				if strings.Contains(l, short(c.SHA)) {
					m[c.Subject] = l
				}
			}
		}
		return m
	}
	d, tx, mk := lines(doc.String()), lines(text.String()), lines(md.String())
	for subject, want := range map[string]string{
		"covered":          "covered by the gated push ver000000000",
		"unpushed":         "UNPUSHED",
		"pre-span":         "UNATTRIBUTABLE (no push span this warden can read)",
		"untrusted source": "UNATTRIBUTABLE (tree gated at src000000000 by untrusted key FP)",
		"reattestable":     "UNVERIFIED (reattestable from src000000000)",
		"bypassed":         "UNVERIFIED (no warden note)",
		"cover refused":    "UNVERIFIED (in the push span of tip000000000, whose note fails: signature does not verify)",
		"gated untrusted":  "UNVERIFIED (tree gated at src000000000 by untrusted key FP, outside the trust anchor)",
	} {
		if !strings.Contains(d[subject], want) {
			t.Fatalf("fixture: doctor's %s line %q lacks %q", subject, d[subject], want)
		}
		if !strings.Contains(tx[subject], want) {
			t.Errorf("audit text %s: %q, want it to contain %q as doctor does", subject, tx[subject], want)
		}
		if !strings.Contains(strings.ToLower(mk[subject]), strings.ToLower(want)) {
			t.Errorf("audit markdown %s: %q, want it to contain %q", subject, mk[subject], want)
		}
	}
}
