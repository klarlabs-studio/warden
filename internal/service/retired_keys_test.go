package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// commitRotation commits a roster that trusts newFP and retires oldFP at
// lastSigned, or deletes oldFP outright when lastSigned is empty.
func commitRotation(t *testing.T, dir, newFP, oldFP, lastSigned string) {
	t.Helper()
	body := "trusted_keys:\n  - " + newFP + "\n"
	if lastSigned != "" {
		body += "retired_keys:\n  - key: " + oldFP + "\n    last_signed: " + lastSigned + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, ".warden.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "--no-verify", "-qm", "rotate")
}

// ADR 0014 §3: a routine rotation keeps the retired key's notes verified up
// to last_signed and refuses them after; deleting the key refuses all of
// them. The bound is ancestry, never the note's own timestamp.
func TestDoctor_RetiredKeysBoundByAncestry(t *testing.T) {
	_, _, newFP := otherKey(t)
	for _, tc := range []struct {
		name      string
		retire    bool
		wantEarly string
		wantLate  string
	}{
		{"retired with last_signed", true, "", "on a commit that is not its last_signed"},
		{"deleted outright", false, "outside the roster", "outside the roster"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, svc := initAdopted(t)
			oldFP := svc.signer.Fingerprint()
			early := fileCommit(t, dir, "early.txt")
			late := fileCommit(t, dir, "late.txt") // signed by the old key after its bound
			for _, c := range []string{early, late} {
				if err := svc.Repo().WriteNote(c, signAs(t, svc, attestRecord(c, "r-"+c[:7]))); err != nil {
					t.Fatal(err)
				}
			}
			bound := ""
			if tc.retire {
				bound = early
			}
			commitRotation(t, dir, newFP, oldFP, bound)

			report, err := svc.Doctor("")
			if err != nil {
				t.Fatal(err)
			}
			if tc.retire && (len(report.Anchor.Retired) != 1 || !report.Anchor.Judges()) {
				t.Errorf("anchor = %+v, want one retired key", report.Anchor)
			}
			for sha, want := range map[string]string{early: tc.wantEarly, late: tc.wantLate} {
				got := statusOf(t, report, sha).SignerRefused
				if (want == "") != (got == "") || !strings.Contains(got, want) {
					t.Errorf("%s: SignerRefused = %q, want %q", sha[:7], got, want)
				}
			}
		})
	}
}

// A retired key's bound also limits it as a reattest source in doctor's gap
// map: a tree it gated before last_signed is a source, one after is not.
func TestDoctor_RetiredKeySourceWithinItsBound(t *testing.T) {
	_, _, newFP := otherKey(t)
	dir, svc := initAdopted(t)
	a := fileCommit(t, dir, "a.txt")
	b := commit(t, dir, svc, "b (same tree as a)")
	if err := svc.Repo().WriteNote(a, signAs(t, svc, attestRecord(a, "rA"))); err != nil {
		t.Fatal(err)
	}
	commitRotation(t, dir, newFP, svc.signer.Fingerprint(), a)
	report, err := svc.Doctor("")
	if err != nil {
		t.Fatal(err)
	}
	if got := statusOf(t, report, b); got.ReattestableFrom != a {
		t.Errorf("b = %+v, want reattestable from %s, signed by a key retired at it", got, a[:7])
	}
}

// reattest takes a retired key's source within its bound and refuses it past
// the bound, so it never writes what doctor would refuse and never refuses
// what doctor advertises.
func TestReattest_RetiredKeySourceWithinItsBound(t *testing.T) {
	_, _, newFP := otherKey(t)
	for _, tc := range []struct {
		name  string
		bound func(a, before string) string
		wrote bool
	}{
		{"source at last_signed", func(a, _ string) string { return a }, true},
		{"source after last_signed", func(_, before string) string { return before }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, svc := initAdopted(t)
			before := fileCommit(t, dir, "before.txt")
			a := fileCommit(t, dir, "a.txt")
			b := commit(t, dir, svc, "b (same tree as a)")
			if err := svc.Repo().WriteNote(a, signAs(t, svc, attestRecord(a, "rA"))); err != nil {
				t.Fatal(err)
			}
			commitRotation(t, dir, newFP, svc.signer.Fingerprint(), tc.bound(a, before))
			res, err := svc.Reattest(b, false)
			if err != nil && tc.wrote {
				t.Fatal(err)
			}
			if res.Wrote != tc.wrote {
				t.Errorf("Wrote = %v, want %v (%+v)", res.Wrote, tc.wrote, res)
			}
		})
	}
}

// A rechecked note and the original it carries are signed separately, and a
// retired key vouches only within its bound, so each signer is judged at its
// own commit: the note at the squash C, the original at the PR head P, which
// is never an ancestor of a last_signed on the branch (review of #496).
func TestDoctor_RecheckedNoteJudgesEachSignerAtItsOwnCommit(t *testing.T) {
	newPub, newPriv, newFP := otherKey(t)
	t.Run("both retired, bound at C: the original on P is past it", func(t *testing.T) {
		f := newRecheckFixture(t, recheckConfig, nil)
		f.write(t, signAs(t, f.svc, f.note(t)))
		anchor := domain.TrustAnchor{Source: domain.AnchorRoster, Keys: []string{newFP},
			Retired: []domain.RetiredKey{{Key: f.keys[0], LastSigned: f.c}}}
		st := f.svc.classify(f.c, anchor)
		if st.SignerRefused != "" {
			t.Fatalf("the note on C is within its signer's bound: %+v", st)
		}
		if len(st.RecheckRefused) == 0 || !strings.Contains(strings.Join(st.RecheckRefused, "; "), "carried original is not a trusted proof") {
			t.Errorf("RecheckRefused = %q, want the original on P refused: its retired signer's bound does not reach P", st.RecheckRefused)
		}
	})
	t.Run("note by a trusted key, original by a retired key within its bound", func(t *testing.T) {
		f := newRecheckFixture(t, recheckConfig, nil)
		f.write(t, sign(t, f.note(t), newPub, newPriv))
		anchor := domain.TrustAnchor{Source: domain.AnchorRoster, Keys: []string{newFP},
			Retired: []domain.RetiredKey{{Key: f.keys[0], LastSigned: f.p}}}
		st := f.svc.classify(f.c, anchor)
		if st.SignerRefused != "" || len(st.RecheckRefused) != 0 {
			t.Errorf("SignerRefused=%q RecheckRefused=%q; want neither: each signer vouches within its bound", st.SignerRefused, st.RecheckRefused)
		}
	})
}

// Squash repositories (review of #496): a PR head P is never an ancestor of
// a last_signed on the trunk, so after a rotation P's note, signed by the
// retired key, no longer vouches for the squash C, and C is no longer
// reattestable. That follows from ADR 0014 §3, and the rotation guide says to
// reattest the open gaps first. This pins both halves: without a
// re-attestation C has no source; with a plain re-attestation signed by a key
// that stays trusted, carrying P's original, C stays verified.
func TestDoctor_RotationInASquashRepository(t *testing.T) {
	newPub, newPriv, newFP := otherKey(t)
	for _, tc := range []struct {
		name       string
		reattested bool
		byOldKey   bool
	}{
		{"no re-attestation", false, false},
		{"re-attested by the key that stays trusted", true, false},
		{"re-attested by the old key, last_signed at the squash", true, true},
	} {
		reattested := tc.reattested
		t.Run(tc.name, func(t *testing.T) {
			dir, svc := initAdopted(t)
			trunk := gitIn(t, dir, "rev-parse", "--abbrev-ref", "HEAD")
			gitIn(t, dir, "checkout", "-q", "-b", "feature")
			p := fileCommit(t, dir, "feature.txt")
			orig := signAs(t, svc, attestRecord(p, "rP"))
			if err := svc.Repo().WriteNote(p, orig); err != nil {
				t.Fatal(err)
			}
			gitIn(t, dir, "checkout", "-q", trunk)
			gitIn(t, dir, "merge", "-q", "--squash", "feature")
			gitIn(t, dir, "commit", "-q", "--no-verify", "-m", "feat: squashed")
			c := gitIn(t, dir, "rev-parse", "HEAD")
			if reattested {
				// A plain re-attestation as reattest writes it, signed by the
				// key that stays trusted.
				rec := orig
				carried := orig
				rec.CommitSHA, rec.ReattestedFrom, rec.CarriedOriginal = c, p, &carried
				rec.PublicKey, rec.Signature, rec.Algorithm = "", "", ""
				signed := sign(t, rec, newPub, newPriv)
				if tc.byOldKey {
					// C is last_signed, so the old key is within its bound there.
					signed = signAs(t, svc, rec)
				}
				if err := svc.Repo().WriteNote(c, signed); err != nil {
					t.Fatal(err)
				}
			}
			// The rotation retires this machine's key at C: everything up to
			// the squash is within its bound, but P, on the feature branch, is not.
			commitRotation(t, dir, newFP, svc.signer.Fingerprint(), c)

			report, err := svc.Doctor("")
			if err != nil {
				t.Fatal(err)
			}
			got := statusOf(t, report, c)
			if reattested {
				if !got.Verified() {
					t.Errorf("C, re-attested under a key that vouches for it after the rotation, must stay verified: %+v", got)
				}
				return
			}
			if got.HasNote || got.Reattestable() || got.UntrustedSourceFrom != p {
				t.Errorf("C = %+v; want no reattest source, and P named as gated only outside the anchor", got)
			}
		})
	}
}

// A bound this clone cannot check vouches for nothing, and says why: the
// commit is not "after" anything warden can see (review of #496).
func TestDoctor_RetiredKeyBoundMissingFromTheClone(t *testing.T) {
	_, _, newFP := otherKey(t)
	dir, svc := initAdopted(t)
	a := fileCommit(t, dir, "a.txt")
	if err := svc.Repo().WriteNote(a, signAs(t, svc, attestRecord(a, "rA"))); err != nil {
		t.Fatal(err)
	}
	commitRotation(t, dir, newFP, svc.signer.Fingerprint(), strings.Repeat("e", 40))
	report, err := svc.Doctor("")
	if err != nil {
		t.Fatal(err)
	}
	got := statusOf(t, report, a).SignerRefused
	if !strings.Contains(got, "is not in this clone, so its bound cannot be checked (fetch the full history)") {
		t.Errorf("SignerRefused = %q, want the bound named as uncheckable here", got)
	}
}
