package service

import (
	"crypto/ed25519"
	"testing"
)

// #491: skipping a merge means "do not require a note on it", not "ignore
// the note it has". When a push's tip is a merge of the base (the documented
// way to update a published branch), its note's span is what vouches for the
// commits below it, and --skip-merges must still read it, under the same bar
// as any cover.
func TestVerifyRange_SkipMergesStillReadsAMergeTipsSpan(t *testing.T) {
	for _, tc := range []struct {
		name      string
		trusted   bool
		wantCover bool
	}{
		{"merge tip signed by a trusted key covers its span", true, true},
		{"merge tip signed outside the trusted keys covers nothing", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, svc := newRepoSvc(t)
			base := commit(t, dir, svc, "base (on the remote)")
			trunk := gitIn(t, dir, "rev-parse", "--abbrev-ref", "HEAD")
			gitIn(t, dir, "checkout", "-q", "-b", "feature")
			a := commit(t, dir, svc, "A, on the branch, never noted on its own")
			gitIn(t, dir, "checkout", "-q", trunk)
			m1 := commit(t, dir, svc, "main moves on")
			if err := svc.Repo().WriteNote(m1, signAs(t, svc, attestRecord(m1, "rM1"))); err != nil {
				t.Fatal(err)
			}
			gitIn(t, dir, "checkout", "-q", "feature")
			gitIn(t, dir, "merge", "-q", "--no-ff", "--no-edit", trunk)
			tip := gitIn(t, dir, "rev-parse", "HEAD")

			rec := signAs(t, svc, spanRecord(base, tip))
			if !tc.trusted {
				pub, priv, err := ed25519.GenerateKey(nil)
				if err != nil {
					t.Fatal(err)
				}
				rec = sign(t, spanRecord(base, tip), pub, priv)
			}
			if err := svc.Repo().WriteNote(tip, rec); err != nil {
				t.Fatal(err)
			}

			pub, _ := svc.SigningKey()
			res, err := svc.VerifyRange(base, tip, RangeVerifyOptions{RequireSigned: true, TrustedKeys: []string{pub}, SkipMerges: true})
			if err != nil {
				t.Fatal(err)
			}
			v := verdict(t, res, a)
			if covered := v.CoveredBy == tip && v.OK(); covered != tc.wantCover {
				t.Errorf("A: CoveredBy=%q reason=%q; want covered=%v", v.CoveredBy, v.Reason, tc.wantCover)
			}
			if res.OK() != tc.wantCover {
				t.Errorf("range OK = %v, want %v: %+v", res.OK(), tc.wantCover, res.Failures())
			}
			for _, c := range res.Commits {
				if c.SHA == tip {
					t.Errorf("the merge tip itself is still skipped, not judged: %+v", c)
				}
			}
		})
	}
}
