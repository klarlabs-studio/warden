package service

import (
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// #497: single-commit verify under the committed roster accepts a retired
// key for its last_signed and that commit's ancestors, and refuses it past
// the bound, as doctor does. Without the retired keys (a pinned --key, which
// replaces the roster) the key is refused everywhere.
func TestVerify_HonoursRetiredKeysWithinTheirBound(t *testing.T) {
	_, _, newFP := otherKey(t)
	dir, svc := initAdopted(t)
	oldFP := svc.signer.Fingerprint()
	early := fileCommit(t, dir, "early.txt")
	late := fileCommit(t, dir, "late.txt")
	for _, c := range []string{early, late} {
		if err := svc.Repo().WriteNote(c, signAs(t, svc, attestRecord(c, "r-"+c[:7]))); err != nil {
			t.Fatal(err)
		}
	}
	commitRotation(t, dir, newFP, oldFP, early)
	retired := svc.WithRetiredKeys([]domain.RetiredKey{{Key: oldFP, LastSigned: early}})

	for _, tc := range []struct {
		name string
		svc  *Service
		sha  string
		want bool
	}{
		{"within the bound, roster with retired keys", retired, early, true},
		{"past the bound, roster with retired keys", retired, late, false},
		{"within the bound, pinned keys only", svc, early, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := tc.svc.VerifyWithPolicy(tc.sha, ExternalReject, newFP)
			if err != nil {
				t.Fatal(err)
			}
			if res.Validated != tc.want || res.Trusted != tc.want {
				t.Errorf("Validated=%v Trusted=%v, want %v", res.Validated, res.Trusted, tc.want)
			}
		})
	}
}

// #497: verify --range reads retired_keys from the BASE, like trusted_keys.
// A commit at the base's bound passes and one past it is refused; a head that
// retires a key itself, for its own commits, earns nothing.
func TestVerifyRange_RetiredKeysComeFromTheBase(t *testing.T) {
	_, _, newFP := otherKey(t)

	t.Run("the base's retired key vouches within its bound", func(t *testing.T) {
		dir, svc := initAdopted(t)
		oldFP := svc.signer.Fingerprint()
		trunk := gitIn(t, dir, "rev-parse", "--abbrev-ref", "HEAD")
		gitIn(t, dir, "checkout", "-q", "-b", "feature")
		x := fileCommit(t, dir, "x.txt")
		y := fileCommit(t, dir, "y.txt")
		for _, c := range []string{x, y} {
			if err := svc.Repo().WriteNote(c, signAs(t, svc, attestRecord(c, "r-"+c[:7]))); err != nil {
				t.Fatal(err)
			}
		}
		gitIn(t, dir, "checkout", "-q", trunk)
		commitRotation(t, dir, newFP, oldFP, x)
		base := gitIn(t, dir, "rev-parse", "HEAD")
		gitIn(t, dir, "checkout", "-q", "feature")
		gitIn(t, dir, "merge", "-q", "--no-ff", "--no-edit", trunk)
		head := gitIn(t, dir, "rev-parse", "HEAD")

		res, err := svc.VerifyRange(base, head, RangeVerifyOptions{UseRoster: true, SkipMerges: true})
		if err != nil {
			t.Fatal(err)
		}
		if v := verdict(t, res, x); !v.OK() {
			t.Errorf("x is the retired key's last_signed: %+v", v)
		}
		if v := verdict(t, res, y); v.Reason != domain.ReasonUntrusted {
			t.Errorf("y is past the bound: reason %q, want %q", v.Reason, domain.ReasonUntrusted)
		}
	})

	t.Run("a head cannot retire a key for itself", func(t *testing.T) {
		dir, svc := initAdopted(t)
		oldFP := svc.signer.Fingerprint()
		commitRotation(t, dir, newFP, oldFP, "") // the base deleted the old key
		base := gitIn(t, dir, "rev-parse", "HEAD")
		x := fileCommit(t, dir, "x.txt")
		if err := svc.Repo().WriteNote(x, signAs(t, svc, attestRecord(x, "rX"))); err != nil {
			t.Fatal(err)
		}
		commitRotation(t, dir, newFP, oldFP, x) // the head retires it at its own commit
		head := gitIn(t, dir, "rev-parse", "HEAD")

		res, err := svc.WithRetiredKeys([]domain.RetiredKey{{Key: oldFP, LastSigned: x}}).
			VerifyRange(base, head, RangeVerifyOptions{UseRoster: true, SkipMerges: true})
		if err != nil {
			t.Fatal(err)
		}
		if v := verdict(t, res, x); v.Reason != domain.ReasonUntrusted {
			t.Errorf("x: reason %q, want %q: the head's retired_keys must not count", v.Reason, domain.ReasonUntrusted)
		}
	})
}

// #500 with #499: a merge tip's note covers its span under --skip-merges, and
// is judged like any cover, by the same per-commit judge: a merge tip signed
// by a retired key covers its span within the key's bound and covers nothing
// past it. The rotation lands on the trunk after the tip exists, so the base
// can name the tip (or an earlier commit) as last_signed.
func TestVerifyRange_ARetiredMergeTipCoversItsSpanWithinItsBound(t *testing.T) {
	for _, tc := range []struct {
		name       string
		boundAtTip bool
	}{
		{"within the bound: the span is covered", true},
		{"past the bound: the span is not covered", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, svc := newRepoSvc(t)
			oldPub, oldPriv, oldFP := otherKey(t)
			_, _, newFP := otherKey(t)
			base0 := commit(t, dir, svc, "base0")
			trunk := gitIn(t, dir, "rev-parse", "--abbrev-ref", "HEAD")
			gitIn(t, dir, "checkout", "-q", "-b", "feature")
			a := commit(t, dir, svc, "A, never noted on its own")
			gitIn(t, dir, "checkout", "-q", trunk)
			m1 := commit(t, dir, svc, "main moves on")
			gitIn(t, dir, "checkout", "-q", "feature")
			gitIn(t, dir, "merge", "-q", "--no-ff", "--no-edit", trunk)
			tip := gitIn(t, dir, "rev-parse", "HEAD")
			if err := svc.Repo().WriteNote(tip, sign(t, spanRecord(base0, tip), oldPub, oldPriv)); err != nil {
				t.Fatal(err)
			}
			gitIn(t, dir, "checkout", "-q", trunk)
			bound := m1 // an ancestor of the tip: the tip is past it
			if tc.boundAtTip {
				bound = tip
			}
			commitRotation(t, dir, newFP, oldFP, bound)
			rotation := gitIn(t, dir, "rev-parse", "HEAD")

			res, err := svc.VerifyRange(rotation, tip, RangeVerifyOptions{UseRoster: true, SkipMerges: true})
			if err != nil {
				t.Fatal(err)
			}
			v := verdict(t, res, a)
			if covered := v.CoveredBy == tip && v.OK(); covered != tc.boundAtTip {
				t.Errorf("A: CoveredBy=%q reason=%q; want covered=%v", v.CoveredBy, v.Reason, tc.boundAtTip)
			}
			if res.OK() != tc.boundAtTip {
				t.Errorf("range OK = %v, want %v: %+v", res.OK(), tc.boundAtTip, res.Failures())
			}
		})
	}
}
