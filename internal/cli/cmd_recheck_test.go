package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/service"
)

// ADR 0011: every surface that refuses a re-attestation for its commit-scoped
// steps names the steps, the reason and the fix (run the gate on the commit).

var notRechecked = []domain.StepName{"commit-msg", "credentials"}

func wantReasonAndFix(t *testing.T, out string) {
	t.Helper()
	for _, want := range []string{"commit-msg, credentials", "never run on", "run the gate on this commit"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestPrintVerify_NotRechecked(t *testing.T) {
	var b bytes.Buffer
	printVerify(&b, service.VerifyResult{SHA: "abcdef1234567890", Record: &domain.RunRecord{},
		NotRechecked: notRechecked, RecheckRefused: true}, true)
	out := b.String()
	if !strings.HasPrefix(out, "unverified abcdef1") || !strings.Contains(out, string(domain.ReasonNotRechecked)) {
		t.Errorf("got %q", out)
	}
	wantReasonAndFix(t, out)
}

func TestPrintVerifyJSON_NotRechecked(t *testing.T) {
	var b, e bytes.Buffer
	res := service.VerifyResult{SHA: "abcdef1234567890", Record: &domain.RunRecord{},
		NotRechecked: notRechecked, RecheckRefused: true}
	if code := printVerifyJSON(&b, &e, res, service.ScopeClaim{}, false, false); code != 0 {
		t.Fatalf("exit %d: %s", code, e.String())
	}
	var got verifyExport
	if err := json.Unmarshal(b.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Validated || len(got.NotRechecked) != 2 {
		t.Errorf("export = %+v", got)
	}
	wantReasonAndFix(t, strings.Join(got.Failures, "\n"))
}

func TestPrintRange_NotRechecked(t *testing.T) {
	var b bytes.Buffer
	printRange(&b, service.RangeVerifyResult{Base: "b", Head: "h", Commits: []domain.CommitVerdict{
		{SHA: "abcdef1234567890", Reason: domain.ReasonNotRechecked, NotRechecked: notRechecked}}})
	out := b.String()
	if !strings.Contains(out, "commit-scoped steps never ran") {
		t.Errorf("hint missing: %s", out)
	}
	wantReasonAndFix(t, out)
}

func TestReportNotRechecked(t *testing.T) {
	cases := map[string]service.ReattestResult{
		"wrote":   {Target: "abcdef1234567890", Source: "1234567890ab", Wrote: true, NotRechecked: notRechecked},
		"refused": {Target: "abcdef1234567890", Source: "1234567890ab", Refused: true, NotRechecked: notRechecked},
		"had":     {Target: "abcdef1234567890", AlreadyHad: true, NotRechecked: notRechecked},
	}
	for name, res := range cases {
		t.Run(name, func(t *testing.T) {
			var b bytes.Buffer
			if code := reportNotRechecked(&b, res, true); code != 1 {
				t.Errorf("exit %d, want 1: the target is not proven", code)
			}
			out := b.String()
			if strings.HasPrefix(out, "warden: re-attested ") {
				t.Error("must not read as a repair: the reattest action counts that prefix")
			}
			want := "NOT"
			if res.Refused {
				want = "nothing was written"
			}
			if !strings.Contains(out, want) {
				t.Errorf("must say %q: %s", want, out)
			}
			wantReasonAndFix(t, out)
		})
	}
}

func TestDoctorRendersNotRechecked(t *testing.T) {
	c := domain.CommitStatus{SHA: "abcdef1234567890", HasNote: true, ChainIntact: true, NotRechecked: notRechecked}
	glyph, state := noteState(&c)
	if glyph == "✓" || !strings.Contains(state, "NOT RE-CHECKED") {
		t.Errorf("noteState = %q %q", glyph, state)
	}
	r := domain.AuditReport{Branch: "main", Adoption: domain.AdoptionRoot, Commits: []domain.CommitStatus{c}}
	var b bytes.Buffer
	printDoctor(&b, r)
	if !strings.Contains(b.String(), "0 verified") || !strings.Contains(b.String(), "1 re-attested with commit-scoped steps never run") {
		t.Errorf("doctor:\n%s", b.String())
	}
	var m bytes.Buffer
	printAuditMarkdown(&m, r)
	if !strings.Contains(m.String(), "not re-checked: commit-msg, credentials") {
		t.Errorf("audit markdown:\n%s", m.String())
	}
	var j, e bytes.Buffer
	if code := printAuditJSON(&j, &e, r); code != 0 {
		t.Fatal(e.String())
	}
	if !strings.Contains(j.String(), `"validated": false`) || !strings.Contains(j.String(), `"not_rechecked": 1`) {
		t.Errorf("audit json:\n%s", j.String())
	}
}

// A commit published inside the span of a not-rechecked tip is not covered:
// every surface must say what verify --range says.
func TestCoveredByANotRecheckedTipRendersNotRechecked(t *testing.T) {
	tip := domain.CommitStatus{SHA: "abcdef1234567890", HasNote: true, ChainIntact: true, NotRechecked: notRechecked}
	mid := domain.CommitStatus{SHA: "1234567890abcdef", CoveredBy: tip.SHA, NotRechecked: notRechecked}
	r := domain.AuditReport{Branch: "main", Adoption: domain.AdoptionRoot, Commits: []domain.CommitStatus{tip, mid}}

	if tally := r.Counts(); tally.Covered != 0 || tally.NotRechecked != 2 {
		t.Errorf("tally = %+v", tally)
	}
	var d bytes.Buffer
	printDoctor(&d, r)
	if strings.Contains(d.String(), "✓") || !strings.Contains(d.String(), "covered by abcdef123456, NOT RE-CHECKED: commit-msg, credentials") {
		t.Errorf("doctor:\n%s", d.String())
	}
	var a bytes.Buffer
	printAuditText(&a, r)
	if strings.Contains(a.String(), "✓") || !strings.Contains(a.String(), "NOT RE-CHECKED") {
		t.Errorf("audit text:\n%s", a.String())
	}
	var m bytes.Buffer
	printAuditMarkdown(&m, r)
	if !strings.Contains(m.String(), "covered by `abcdef123456`, not re-checked: commit-msg, credentials") {
		t.Errorf("audit markdown:\n%s", m.String())
	}
	if got := stateOf(&mid); got != "reattested_not_rechecked" {
		t.Errorf("evidence state = %q, want reattested_not_rechecked (not covered)", got)
	}
}
