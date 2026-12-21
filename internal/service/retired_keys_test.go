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
		{"retired with last_signed", true, "", "after its last_signed"},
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
	_ = domain.AnchorRoster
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
