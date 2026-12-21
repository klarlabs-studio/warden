package service

import (
	"crypto/ed25519"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// otherKey is a signer that is not this machine and not, unless a test puts
// it there, on any roster.
func otherKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	fp := sign(t, attestRecord("x", "r"), pub, priv).SignerFingerprint()
	return pub, priv, fp
}

// commitRoster commits a trusted_keys roster at the branch tip.
func commitRoster(t *testing.T, dir string, keys ...string) string {
	t.Helper()
	writeTrustedKeys(t, dir, keys)
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "--no-verify", "-qm", "roster")
	return gitIn(t, dir, "rev-parse", "HEAD")
}

// fileCommit makes a commit with its own tree, so no other commit in a test
// is tree-identical to it by accident.
func fileCommit(t *testing.T, dir, name string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", name)
	gitIn(t, dir, "commit", "--no-verify", "-qm", name)
	return gitIn(t, dir, "rev-parse", "HEAD")
}

// Row 3 and row 7 under the roster at the tip, by default (owner decision 1).
func TestDoctor_JudgesSignersAgainstTheRosterAtTheTip(t *testing.T) {
	_, _, otherFP := otherKey(t)
	for _, tc := range []struct {
		name    string
		roster  func(svc *Service) []string
		sign    bool
		refused string
	}{
		{"signer on the roster", func(svc *Service) []string { return []string{svc.signer.Fingerprint()} }, true, ""},
		{"signer outside the roster", func(*Service) []string { return []string{otherFP} }, true, "signed by a key outside the roster"},
		{"unsigned under a roster", func(*Service) []string { return []string{otherFP} }, false, "unsigned"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, svc := initAdopted(t)
			commitRoster(t, dir, tc.roster(svc)...)
			a := fileCommit(t, dir, "a.txt")
			rec := attestRecord(a, "rA")
			if tc.sign {
				rec = signAs(t, svc, rec)
			}
			if err := svc.Repo().WriteNote(a, rec); err != nil {
				t.Fatal(err)
			}
			report, err := svc.Doctor("")
			if err != nil {
				t.Fatal(err)
			}
			if report.Anchor.Source != domain.AnchorRoster || report.Anchor.At == "" {
				t.Errorf("Anchor = %+v, want the roster at the tip", report.Anchor)
			}
			got := statusOf(t, report, a)
			if !strings.Contains(got.SignerRefused, tc.refused) || (tc.refused == "") != (got.SignerRefused == "") {
				t.Errorf("SignerRefused = %q, want %q", got.SignerRefused, tc.refused)
			}
			if tc.refused != "" && !strings.Contains(got.SignerRefused, "(") && tc.refused != "unsigned" {
				t.Errorf("a refusal names the signer: %q", got.SignerRefused)
			}
		})
	}
}

// Pins replace the roster, as in verify; without either nothing is judged.
func TestDoctor_PinsReplaceTheRosterAndNoAnchorJudgesNothing(t *testing.T) {
	_, _, otherFP := otherKey(t)
	dir, svc := initAdopted(t)
	commitRoster(t, dir, otherFP)
	a := fileCommit(t, dir, "a.txt")
	if err := svc.Repo().WriteNote(a, signAs(t, svc, attestRecord(a, "rA"))); err != nil {
		t.Fatal(err)
	}
	report, err := svc.DoctorWith("", DoctorOptions{Keys: []string{svc.signer.Fingerprint()}})
	if err != nil {
		t.Fatal(err)
	}
	if report.Anchor.Source != domain.AnchorPins || statusOf(t, report, a).SignerRefused != "" {
		t.Errorf("pinned key must judge a verified: anchor %+v, %+v", report.Anchor, statusOf(t, report, a))
	}

	dir2, svc2 := initAdopted(t)
	b := fileCommit(t, dir2, "b.txt")
	if err := svc2.Repo().WriteNote(b, attestRecord(b, "rB")); err != nil {
		t.Fatal(err)
	}
	none, err := svc2.Doctor("")
	if err != nil {
		t.Fatal(err)
	}
	if none.Anchor.Source != domain.AnchorNone || statusOf(t, none, b).SignerRefused != "" || none.Counts().Verified != 1 {
		t.Errorf("no anchor: signers are not judged: %+v %+v", none.Anchor, statusOf(t, none, b))
	}
	if _, err := svc2.DoctorWith("", DoctorOptions{RequireAnchor: true}); err == nil || !strings.Contains(err.Error(), "no trust anchor") {
		t.Errorf("--require-anchor with none must refuse to run, got %v", err)
	}
}

// §5: a roster warden cannot read is not a missing roster.
func TestDoctor_AnUnreadableRosterFailsClosed(t *testing.T) {
	dir, svc := initAdopted(t)
	if err := os.WriteFile(filepath.Join(dir, ".warden.yaml"), []byte("trusted_keys: [unterminated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "--no-verify", "-qm", "broken config")
	if _, err := svc.Doctor(""); err == nil || !strings.Contains(err.Error(), "roster") {
		t.Errorf("an unreadable roster must stop doctor, got %v", err)
	}
}

// Row 9 through row 3: a span whose tip is signed outside the anchor covers
// nothing, under its own reason.
func TestDoctor_ASpanSignedOutsideTheRosterCoversNothing(t *testing.T) {
	_, _, otherFP := otherKey(t)
	dir, svc := initAdopted(t)
	base := commitRoster(t, dir, otherFP)
	mid := fileCommit(t, dir, "mid.txt")
	tip := fileCommit(t, dir, "tip.txt")
	if err := svc.Repo().WriteNote(tip, signAs(t, svc, spanRecord(base, tip))); err != nil {
		t.Fatal(err)
	}
	report, err := svc.Doctor("")
	if err != nil {
		t.Fatal(err)
	}
	m := statusOf(t, report, mid)
	if m.Covered() || !m.CoverRefused() || !strings.Contains(m.CoverRefusedWhy, "outside the roster") {
		t.Errorf("mid = %+v, want cover refused: signed outside the roster", m)
	}
}

// Rows 11 and 12, and §6's doctor half: under an anchor only an anchored
// signer is a reattest source. This machine's key is not part of the anchor.
func TestDoctor_OnlyAnAnchoredSourceIsReattestable(t *testing.T) {
	pub, priv, otherFP := otherKey(t)
	for _, tc := range []struct {
		name         string
		signByOther  bool
		rosterOther  bool
		reattestable bool
	}{
		{"source signed by the anchored key", true, true, true},
		{"source signed by this machine, roster lists another", false, true, false},
		{"source signed by a key outside the roster", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, svc := initAdopted(t)
			if tc.rosterOther {
				commitRoster(t, dir, otherFP)
			} else {
				commitRoster(t, dir, svc.signer.Fingerprint())
			}
			a := fileCommit(t, dir, "a.txt")
			b := commit(t, dir, svc, "b (same tree as a)")
			rec := attestRecord(a, "rA")
			if tc.signByOther {
				rec = sign(t, rec, pub, priv)
			} else {
				rec = signAs(t, svc, rec)
			}
			if err := svc.Repo().WriteNote(a, rec); err != nil {
				t.Fatal(err)
			}
			report, err := svc.Doctor("")
			if err != nil {
				t.Fatal(err)
			}
			got := statusOf(t, report, b)
			if got.Reattestable() != tc.reattestable {
				t.Errorf("Reattestable = %v, want %v (%+v)", got.Reattestable(), tc.reattestable, got)
			}
			// The fixture has no remote, so row 10 (unpushed) outranks row 12;
			// the domain tests cover that precedence. What doctor must record
			// is the untrusted source, under an anchor.
			if !tc.reattestable && (got.UntrustedSourceFrom != a || !got.SignersJudged) {
				t.Errorf("a tree gated only outside the anchor names its source for row 12: %+v", got)
			}
		})
	}
}

// §6's reattest half: under a roster, reattest takes no source the roster
// does not anchor, this machine's own key included, so it never writes a
// note doctor would refuse.
func TestReattest_UnderARosterTakesSourcesOnlyFromIt(t *testing.T) {
	_, _, otherFP := otherKey(t)
	dir, svc := initAdopted(t)
	commitRoster(t, dir, otherFP)
	a := fileCommit(t, dir, "a.txt")
	b := commit(t, dir, svc, "b (same tree as a)")
	if err := svc.Repo().WriteNote(a, signAs(t, svc, attestRecord(a, "rA"))); err != nil {
		t.Fatal(err)
	}
	res, err := svc.Reattest(b, false)
	if err == nil && res.Wrote {
		t.Errorf("reattest carried a source signed outside the roster: %+v", res)
	}
}

// §5 applies to reattest too: a .warden.yaml warden cannot read is not one
// without a roster. Falling back to this machine's key would carry a source
// the roster may not name, so reattest refuses and writes nothing.
func TestReattest_AnUnreadableConfigFailsClosed(t *testing.T) {
	dir, svc := initAdopted(t)
	a := fileCommit(t, dir, "a.txt")
	b := commit(t, dir, svc, "b (same tree as a)")
	if err := svc.Repo().WriteNote(a, signAs(t, svc, attestRecord(a, "rA"))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".warden.yaml"), []byte("trusted_keys: [unterminated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := svc.Reattest(b, false)
	if err == nil || res.Wrote {
		t.Errorf("reattest with an unreadable config: res %+v, err %v; want an error and nothing written", res, err)
	}
	if rec, _ := svc.Repo().ReadNote(b); rec != nil {
		t.Errorf("a note was written on %s: %+v", b, rec)
	}
}
