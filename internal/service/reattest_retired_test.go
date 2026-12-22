package service

import (
	"os"
	"path/filepath"
	"testing"
)

// #500 review: reattest judges a note it might replace as doctor does. A
// note signed by a retired key within its bound holds, so a sweep after a
// rotation, run from a machine without the old key, leaves it alone; one
// past the bound is still repaired from a source within it.
func TestReattest_LeavesARetiredKeysNoteWithinItsBound(t *testing.T) {
	for _, tc := range []struct {
		name        string
		boundAtB    bool
		retiredOnly bool
		wantWrite   bool
	}{
		{"within the bound: left alone", true, false, false},
		{"past the bound: repaired from a source within it", false, false, true},
		// A roster of retired keys alone is still a roster: the note past
		// the bound is judged, not waved through as if nothing were pinned.
		{"only retired_keys, past the bound: repaired", false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, svc := initAdopted(t) // this machine's key is not the old one
			oldPub, oldPriv, oldFP := otherKey(t)
			_, _, newFP := otherKey(t)
			a := fileCommit(t, dir, "a.txt")
			b := commit(t, dir, svc, "b (same tree as a)")
			for _, c := range []string{a, b} {
				if err := svc.Repo().WriteNote(c, sign(t, attestRecord(c, "r-"+c[:7]), oldPub, oldPriv)); err != nil {
					t.Fatal(err)
				}
			}
			bound := a
			if tc.boundAtB {
				bound = b
			}
			if tc.retiredOnly {
				body := "retired_keys:\n  - key: " + oldFP + "\n    last_signed: " + bound + "\n"
				if err := os.WriteFile(filepath.Join(dir, ".warden.yaml"), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
				gitIn(t, dir, "add", "-A")
				gitIn(t, dir, "commit", "--no-verify", "-qm", "retire, no trusted key")
			} else {
				commitRotation(t, dir, newFP, oldFP, bound)
			}
			before, err := svc.Repo().ReadNote(b)
			if err != nil {
				t.Fatal(err)
			}

			res, err := svc.Reattest(b, false)
			if err != nil {
				t.Fatal(err)
			}
			if res.Wrote != tc.wantWrite {
				t.Fatalf("Reattest(b): Wrote=%v AlreadyHad=%v source=%q, want Wrote=%v", res.Wrote, res.AlreadyHad, res.Source, tc.wantWrite)
			}
			if tc.wantWrite {
				if res.Source != a {
					t.Errorf("source = %q, want a (%s), the commit within the bound", res.Source, a[:7])
				}
				return
			}
			all, err := svc.ReattestAll("", false, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range all {
				if r.Wrote {
					t.Errorf("ReattestAll wrote %+v", r)
				}
			}
			after, err := svc.Repo().ReadNote(b)
			if err != nil {
				t.Fatal(err)
			}
			if after.RunID != before.RunID || after.Signature != before.Signature || after.ReattestedFrom != "" {
				t.Errorf("b's original note was replaced: %+v", after)
			}
		})
	}
}

// A push tip signed by a retired key within its bound keeps its note, and
// with it the span that covers the commits below it: after a sweep those
// commits stay covered and the tip verified, and a second sweep writes
// nothing.
func TestReattest_KeepsARetiredPushTipsSpan(t *testing.T) {
	dir, svc := initAdopted(t)
	oldPub, oldPriv, oldFP := otherKey(t)
	_, _, newFP := otherKey(t)
	a := fileCommit(t, dir, "x.txt")
	if err := svc.Repo().WriteNote(a, sign(t, attestRecord(a, "rA"), oldPub, oldPriv)); err != nil {
		t.Fatal(err)
	}
	c := fileCommit(t, dir, "y.txt") // never noted: only the tip's span covers it
	gitIn(t, dir, "rm", "-q", "y.txt")
	gitIn(t, dir, "commit", "--no-verify", "-qm", "tip (same tree as a)")
	tip := gitIn(t, dir, "rev-parse", "HEAD")
	if err := svc.Repo().WriteNote(tip, sign(t, spanRecord(a, tip), oldPub, oldPriv)); err != nil {
		t.Fatal(err)
	}
	commitRotation(t, dir, newFP, oldFP, tip)

	check := func(when string) {
		t.Helper()
		rep, err := svc.Doctor("")
		if err != nil {
			t.Fatal(err)
		}
		if st := statusOf(t, rep, c); !st.Covered() {
			t.Errorf("%s: c = %+v, want covered by the tip's span", when, st)
		}
		if st := statusOf(t, rep, tip); !st.Verified() {
			t.Errorf("%s: tip = %+v, want verified", when, st)
		}
		if rec, err := svc.Repo().ReadNote(tip); err != nil || rec.CoversFrom != a {
			t.Errorf("%s: tip note CoversFrom = %q (err %v), want %s", when, rec.CoversFrom, err, a[:7])
		}
	}
	check("before")
	if res, err := svc.Reattest(tip, false); err != nil || res.Wrote {
		t.Fatalf("Reattest(tip) = %+v, %v: must leave it alone", res, err)
	}
	for sweep := 1; sweep <= 2; sweep++ {
		all, err := svc.ReattestAll("", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range all {
			if r.Wrote {
				t.Errorf("sweep %d wrote %+v", sweep, r)
			}
		}
	}
	check("after two sweeps")
}

// A rechecked note judged without pins is judged against the roster at the
// trusted anchor; that roster's retired keys vouch within their bound there
// too (#500), each signer at its own commit.
func TestRecheckTrust_TheAnchorsRetiredKeysWithinTheirBound(t *testing.T) {
	dir, svc := initAdopted(t)
	oldPub, oldPriv, oldFP := otherKey(t)
	_, _, newFP := otherKey(t)
	early := fileCommit(t, dir, "early.txt")
	late := fileCommit(t, dir, "late.txt")
	commitRotation(t, dir, newFP, oldFP, early)
	anchor := gitIn(t, dir, "rev-parse", "HEAD")

	judge, err := svc.recheckTrust(nil, declAnchor{sha: anchor, name: "the anchor"})
	if err != nil {
		t.Fatal(err)
	}
	recEarly := sign(t, attestRecord(early, "rE"), oldPub, oldPriv)
	recLate := sign(t, attestRecord(late, "rL"), oldPub, oldPriv)
	if !judge(&recEarly, early) {
		t.Error("the anchor's retired key must vouch for its last_signed")
	}
	if judge(&recLate, late) {
		t.Error("the anchor's retired key must not vouch past its bound")
	}
	if pinned, _ := svc.recheckTrust([]string{newFP}, declAnchor{sha: anchor}); pinned(&recEarly, early) {
		t.Error("pins replace the roster, retired keys included")
	}
}
