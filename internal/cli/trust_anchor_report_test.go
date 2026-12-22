package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// ADR 0014 §7: fleet reports each repository's anchor, counts the adopted
// ones with none in the rollup and names them, as it names stalled ones. No
// anchor is flagged, never failed: it is an opt-out, not a defect.
func TestPrintFleet_FlagsRepositoriesWithNoAnchor(t *testing.T) {
	rep := fleetReport{
		Adopted: 3, NoAnchor: 2, Commits: 6, Verified: 4, Untrusted: 2,
		Repos: []fleetRepo{
			{Path: "/x/rostered", Adopted: true, TrustAnchor: "roster", Commits: 4, Verified: 2, Untrusted: 2},
			{Path: "/x/open", Adopted: true, TrustAnchor: "none", Commits: 1, Verified: 1},
			{Path: "/x/also-open", Adopted: true, TrustAnchor: "none", Commits: 1, Verified: 1},
		},
	}
	var b strings.Builder
	printFleet(&b, rep)
	out := b.String()
	for _, want := range []string{
		"2 without a trust anchor (signers not judged): also-open, open",
		"2 untrusted (gated, but no signer the trust anchor names proves it)",
		"rostered",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("fleet output missing %q:\n%s", want, out)
		}
	}
	var js bytes.Buffer
	if err := json.NewEncoder(&js).Encode(rep); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"no_anchor":2`, `"trust_anchor":"roster"`, `"trust_anchor":"none"`} {
		if !strings.Contains(js.String(), want) {
			t.Errorf("fleet json missing %s:\n%s", want, js.String())
		}
	}
}

// The anchor's name is one of three words, whatever the report carries.
func TestTrustAnchor_Name(t *testing.T) {
	for a, want := range map[*domain.TrustAnchor]string{
		{Source: domain.AnchorRoster, Keys: []string{"k"}}: "roster",
		{Source: domain.AnchorPins, Keys: []string{"k"}}:   "pins",
		{Source: domain.AnchorNone}:                        "none",
		{}:                                                 "none",
		{Source: domain.AnchorRoster}:                      "none", // a roster that names nobody judges nothing
	} {
		if got := a.Name(); got != want {
			t.Errorf("%+v.Name() = %q, want %q", *a, got, want)
		}
	}
}

// audit json and axi carry the anchor per report: what the signers were
// judged against, and how many keys that was.
func TestAuditJSONAndAxi_ReportTheAnchor(t *testing.T) {
	r := domain.AuditReport{Branch: "main", Adoption: "adopt",
		Anchor: domain.TrustAnchor{Source: domain.AnchorRoster, Keys: []string{"a", "b"}, At: "tip0000000000001",
			Retired: []domain.RetiredKey{{Key: "c", LastSigned: "d"}}},
		Commits: []domain.CommitStatus{{SHA: "abc", HasNote: true, ChainIntact: true}}}
	var js, errb bytes.Buffer
	if code := printAuditJSON(&js, &errb, r); code != 0 {
		t.Fatal(errb.String())
	}
	var exp auditExport
	if err := json.Unmarshal(js.Bytes(), &exp); err != nil {
		t.Fatal(err)
	}
	if exp.TrustAnchor != "roster" || exp.AnchorKeys != 2 || exp.RetiredKeys != 1 || exp.AnchorAt != "tip0000000000001" {
		t.Errorf("audit json anchor = %q/%d/%d/%q", exp.TrustAnchor, exp.AnchorKeys, exp.RetiredKeys, exp.AnchorAt)
	}
	var axi bytes.Buffer
	if code := axiAuditReport(func(string) (domain.AuditReport, error) { return r, nil }, nil, &axi, &errb); code != 0 {
		t.Fatal(errb.String())
	}
	for _, want := range []string{"trust_anchor: roster", "anchor_keys: 2", "retired_keys: 1"} {
		if !strings.Contains(axi.String(), want) {
			t.Errorf("axi missing %q:\n%s", want, axi.String())
		}
	}
}
