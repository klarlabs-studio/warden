package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// anchoredReport is judged against a roster: one note signed outside it
// (row 3), one gap gated only outside it (row 12), one verified anchor.
func anchoredReport() domain.AuditReport {
	return domain.AuditReport{Branch: "main", Adoption: "adopt000000000",
		Anchor: domain.TrustAnchor{Source: domain.AnchorRoster, Keys: []string{"SHA256:ci"}, At: "tip000000000001"},
		Commits: []domain.CommitStatus{
			{SHA: "row3000000000001", Subject: "signed outside", HasNote: true, ChainIntact: true, RunID: "r3",
				SignerRefused: "signed by a key outside the roster (SHA256:dev)", SignersJudged: true},
			{SHA: "row12000000000002", Subject: "gated outside", UntrustedSourceFrom: "src000000000000",
				UntrustedSigner: "SHA256:dev", SignersJudged: true},
			{SHA: "ok00000000000003", Subject: "anchored", HasNote: true, ChainIntact: true, RunID: "r1", SignersJudged: true},
		}}
}

func TestTrustAnchor_DoctorAndAudit(t *testing.T) {
	r := anchoredReport()
	if got := r.Counts(); got.Verified != 1 || got.Unverified != 2 || got.Defective != 0 || got.Unknown != 0 {
		t.Fatalf("Counts = %+v, want 1 verified, 2 unverified, nothing defective or unknown", got)
	}
	var doc bytes.Buffer
	printDoctor(&doc, r)
	for _, want := range []string{
		"✗ row300000000",
		"NOT ANCHORED: signed by a key outside the roster (SHA256:dev) (not verified)",
		"signers judged against the roster at tip000000000 (1 trusted)",
	} {
		if !strings.Contains(doc.String(), want) {
			t.Errorf("doctor missing %q:\n%s", want, doc.String())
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
	if exp.Commits[0].Validated || exp.Commits[0].SignerRefused == "" || !exp.Commits[2].Validated {
		t.Errorf("audit json: %+v", exp.Commits)
	}
}

func TestTrustAnchor_LineNamesEveryAnchor(t *testing.T) {
	for _, tc := range []struct {
		a    domain.TrustAnchor
		want string
	}{
		{domain.TrustAnchor{Source: domain.AnchorPins, Keys: []string{"a", "b"}}, "signers judged against 2 pinned key(s)"},
		{domain.TrustAnchor{Source: domain.AnchorRoster, Keys: []string{"a"}, At: "abcdef1234567"}, "against the roster at abcdef123456 (1 trusted)"},
		{domain.TrustAnchor{Source: domain.AnchorNone}, "signers not judged: no trusted_keys roster and no --key"},
		{domain.TrustAnchor{Source: domain.AnchorRoster, Keys: []string{"a"}, At: "abcdef1234567",
			Retired: []domain.RetiredKey{{Key: "b", LastSigned: "c"}}}, "(1 trusted, 1 retired)"},
		{domain.TrustAnchor{}, "signers not judged"},
	} {
		if got := anchorLine(tc.a); !strings.Contains(got, tc.want) {
			t.Errorf("anchorLine(%+v) = %q, want %q", tc.a, got, tc.want)
		}
	}
}

// Rows 3 and 12 are evidence exceptions with their own reasons and the fixes
// ADR 0014 §7 names.
func TestTrustAnchor_Evidence(t *testing.T) {
	ev := domain.NewEvidence(anchoredReport(), domain.EvidenceOptions{Tool: "warden test", Repository: "/repo"})
	xs := map[string]domain.Exception{}
	for _, x := range ev.Exceptions() {
		xs[x.Subject] = x
	}
	if x := xs["signed outside"]; !strings.Contains(x.Reason, "outside the roster") || !strings.Contains(x.Remediation, "trusted_keys") {
		t.Errorf("row 3 exception = %+v", x)
	}
	if x := xs["gated outside"]; !strings.Contains(x.Reason, "the trust anchor does not name") || !strings.Contains(x.Remediation, "run the gate on row12000000") {
		t.Errorf("row 12 exception = %+v", x)
	}
	if _, ok := xs["anchored"]; ok || len(xs) != 2 {
		t.Errorf("exceptions = %+v, want exactly rows 3 and 12", xs)
	}
}

// Row 12 reads as unverified in doctor, and rows 3 and 12 are exceptions in
// the evidence population, never "verified" or an OSCAL observation.
func TestTrustAnchor_Row12AndEvidenceStates(t *testing.T) {
	r := anchoredReport()
	var doc bytes.Buffer
	printDoctor(&doc, r)
	if !strings.Contains(doc.String(), "UNVERIFIED (tree gated at src000000000 by untrusted key SHA256:dev, outside the trust anchor)") {
		t.Errorf("doctor row 12:\n%s", doc.String())
	}
	ev := domain.NewEvidence(r, domain.EvidenceOptions{Tool: "warden test", Repository: "/repo"})
	var js, errb bytes.Buffer
	if code := printEvidenceJSON(&js, &errb, ev); code != 0 {
		t.Fatal(errb.String())
	}
	var d evidenceJSON
	if err := json.Unmarshal(js.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	for _, p := range d.Population {
		want := "exception"
		if p.Subject == "anchored" {
			want = "verified"
		}
		if p.State != want {
			t.Errorf("%s: state %q, want %q", p.Subject, p.State, want)
		}
	}
	var oscal bytes.Buffer
	if code := printEvidenceOSCAL(&oscal, &errb, ev); code != 0 {
		t.Fatal(errb.String())
	}
	if strings.Contains(oscal.String(), "(signed outside) passed the configured gate") {
		t.Error("OSCAL records a commit signed outside the anchor as having passed the gate")
	}
}

// An explicit --key that names no key must not fall back to the roster, or
// to judging nobody: "$UNSET" is a mistake, not a choice (review of #495).
// Repeated --key flags accumulate, as the ADR says, instead of keeping the
// last one.
func TestDoctor_KeyFlag(t *testing.T) {
	for _, arg := range []string{"", ",", " , "} {
		var out, errb bytes.Buffer
		if code := cmdDoctor([]string{"--key", arg}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "names no key") {
			t.Errorf("doctor --key %q: exit %d, want 2 (usage) naming the empty key\n%s", arg, code, errb.String())
		}
	}
	var keys doctorKeys
	for _, v := range []string{"a,b", "c"} {
		if err := keys.Set(v); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(keys, " ") != "a b c" {
		t.Errorf("repeated --key = %v, want a b c", keys)
	}
}
