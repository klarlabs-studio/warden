package cli

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// verifiedWord finds every "verified" with what precedes it, so a "not
// verified" or an "unverified" can be told from a claim.
var verifiedWord = regexp.MustCompile(`(?i)(not |un)?verified`)

// claimsVerified reports whether line calls the commit verified: a
// "verified" with no "un" or "not " in front of it.
func claimsVerified(line string) bool {
	for _, m := range verifiedWord.FindAllStringSubmatch(line, -1) {
		if m[1] == "" {
			return true
		}
	}
	return false
}

// For every combination of note states, a commit that is not Verified() is
// never called verified (nor given the ✓ glyph) by doctor, audit text or
// audit markdown, and one that is Verified() is marked verified by all three.
// The renderers once had separate switches, and markdown missed row 3.
func TestNoteRendering_NeverCallsAnUnverifiedNoteVerified(t *testing.T) {
	n := 0
	for _, defect := range []string{"", domain.DefectChainBroken, domain.DefectSignatureInvalid} {
		for _, signer := range []string{"", "unsigned", "signed by a key outside the roster (FP)"} {
			for _, recheck := range [][]string{nil, {"its recheck base x is not y"}} {
				for _, notRe := range [][]domain.StepName{nil, {"commit-msg"}} {
					for _, affected := range []bool{false, true} {
						c := domain.CommitStatus{SHA: "abc000000000001", Subject: "s", HasNote: true, RunID: "r",
							ChainIntact: defect == "", NoteDefect: defect, SignerRefused: signer,
							RecheckRefused: recheck, NotRechecked: notRe, Affected: affected, Scope: "affected 1/2"}
						if !c.ChainIntact && (signer != "" || recheck != nil || notRe != nil || affected) {
							continue // a defective note is classified no further
						}
						n++
						r := domain.AuditReport{Branch: "main", Adoption: "adopt", Commits: []domain.CommitStatus{c}}
						var doc, text, md bytes.Buffer
						printDoctor(&doc, r)
						printAuditText(&text, r)
						printAuditMarkdown(&md, r)
						for name, out := range map[string]string{"doctor": doc.String(), "audit text": text.String(), "audit markdown": md.String()} {
							line := ""
							for _, l := range strings.Split(out, "\n") {
								if strings.Contains(l, "abc000000000") {
									line = l
								}
							}
							if line == "" {
								t.Fatalf("%s printed no line for the commit:\n%s", name, out)
							}
							if !c.Verified() && (claimsVerified(line) || strings.Contains(line, "✓")) {
								t.Errorf("%s calls a note that is not Verified() verified: %q", name, line)
							}
							// doctor and audit text mark a verified note with ✓
							// ("chain-intact"); markdown, which has no glyph, says so.
							if c.Verified() && !strings.Contains(line, "✓") && !claimsVerified(line) {
								t.Errorf("%s does not call a Verified() note verified: %q", name, line)
							}
						}
					}
				}
			}
		}
	}
	if n < 20 {
		t.Fatalf("only %d combinations exercised", n)
	}
}
