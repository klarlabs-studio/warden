package service

import (
	"os"
	"path/filepath"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// #503: the commit key (single-commit verify, and attest, which reads it)
// honors retired keys the caller pins, as the proof keys do since #502: a
// note the retired key signed is trusted for its last_signed and that
// commit's ancestors, refused past the bound, refused without the pin, and a
// retired key that signed nothing here vouches for nothing on its own.
func TestVerify_PinnedRetiredKeysForTheCommitKey(t *testing.T) {
	_, _, newFP := otherKey(t)
	_, _, strangerFP := otherKey(t)
	dir, svc := initAdopted(t)
	oldFP := svc.signer.Fingerprint()
	early := fileCommit(t, dir, "early.txt")
	late := fileCommit(t, dir, "late.txt")
	for _, c := range []string{early, late} {
		if err := svc.Repo().WriteNote(c, signAs(t, svc, attestRecord(c, "r-"+c[:7]))); err != nil {
			t.Fatal(err)
		}
	}
	pinned := svc.WithPinnedRetiredKeys([]domain.RetiredKey{{Key: oldFP, LastSigned: early}})
	for _, tc := range []struct {
		name string
		svc  *Service
		keys []string
		sha  string
		want bool
	}{
		{"within the bound", pinned, []string{newFP}, early, true},
		{"past the bound", pinned, []string{newFP}, late, false},
		{"not pinned", svc, []string{newFP}, early, false},
		{"only the retired key pinned, within the bound", pinned, nil, early, true},
		{"only the retired key pinned, past the bound", pinned, nil, late, false},
		{"only an unrelated retired key pinned", svc.WithPinnedRetiredKeys([]domain.RetiredKey{{Key: strangerFP, LastSigned: late}}), nil, early, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := tc.svc.VerifyWithPolicy(tc.sha, ExternalReject, tc.keys...)
			if err != nil {
				t.Fatal(err)
			}
			if res.Validated != tc.want || res.Trusted != tc.want {
				t.Errorf("Validated=%v Trusted=%v, want %v", res.Validated, res.Trusted, tc.want)
			}
		})
	}
}

// The bound of a pinned retired key is read over hash-verified objects, for
// the commit key as for the proof keys: a grafts file that makes plain git
// read the judged commit as the bound's ancestor earns it nothing.
func TestVerify_APinnedRetiredKeysBoundIsReadVerified(t *testing.T) {
	t.Setenv("GIT_NO_REPLACE_OBJECTS", "1")
	_, _, newFP := otherKey(t)
	dir, svc := initAdopted(t)
	oldFP := svc.signer.Fingerprint()
	x := fileCommit(t, dir, "x.txt")
	if err := svc.Repo().WriteNote(x, signAs(t, svc, attestRecord(x, "rX"))); err != nil {
		t.Fatal(err)
	}
	trunk := gitIn(t, dir, "rev-parse", "--abbrev-ref", "HEAD")
	gitIn(t, dir, "checkout", "-q", "-b", "side", x+"^")
	b := fileCommit(t, dir, "side.txt")
	gitIn(t, dir, "checkout", "-q", trunk)
	pinned := svc.WithPinnedRetiredKeys([]domain.RetiredKey{{Key: oldFP, LastSigned: b}})
	if res, err := pinned.VerifyWithPolicy(x, ExternalReject, newFP); err != nil || res.Validated {
		t.Fatalf("x is not an ancestor of the bound: %v %+v", err, res.Validated)
	}
	info := filepath.Join(dir, ".git", "info")
	if err := os.MkdirAll(info, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(info, "grafts"), []byte(b+" "+x+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if within, err := svc.Repo().IsAncestor(x, b); err != nil || !within {
		t.Fatalf("the fixture is wrong: plain git must follow the graft to x: %v %v", within, err)
	}
	res, err := pinned.VerifyWithPolicy(x, ExternalReject, newFP)
	if err != nil {
		t.Fatal(err)
	}
	if res.Validated || res.Trusted {
		t.Fatalf("a grafted bound vouched for x: validated %v trusted %v", res.Validated, res.Trusted)
	}
}

// verify --range with pins (#503): the pinned retired key is judged like the
// pinned trusted keys, within its bound, and the base's roster is not read,
// whatever it says about the key.
func TestVerifyRange_PinnedRetiredKeys(t *testing.T) {
	_, _, newFP := otherKey(t)
	for _, tc := range []struct {
		name string
		keys func(newFP string) []string
	}{
		{"with --key", func(fp string) []string { return []string{fp} }},
		{"only a retired key pinned", func(string) []string { return nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, svc := initAdopted(t)
			oldFP := svc.signer.Fingerprint()
			// The base's roster retires the old key with a bound PAST y: were
			// it read, y would pass.
			base := gitIn(t, dir, "rev-parse", "HEAD")
			x := fileCommit(t, dir, "x.txt")
			y := fileCommit(t, dir, "y.txt")
			for _, c := range []string{x, y} {
				if err := svc.Repo().WriteNote(c, signAs(t, svc, attestRecord(c, "r-"+c[:7]))); err != nil {
					t.Fatal(err)
				}
			}
			head := gitIn(t, dir, "rev-parse", "HEAD")
			gitIn(t, dir, "checkout", "-q", base)
			commitRotation(t, dir, newFP, oldFP, y)
			base = gitIn(t, dir, "rev-parse", "HEAD")
			gitIn(t, dir, "checkout", "-q", head)
			gitIn(t, dir, "merge", "-q", "--no-ff", "--no-edit", base)
			head = gitIn(t, dir, "rev-parse", "HEAD")

			res, err := svc.VerifyRange(base, head, RangeVerifyOptions{
				TrustedKeys: tc.keys(newFP),
				RetiredKeys: []domain.RetiredKey{{Key: oldFP, LastSigned: x}},
				// Asked for, and still not read: pins win outright.
				UseRoster:  true,
				SkipMerges: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if res.RosterFromBase {
				t.Fatal("pins must replace the base's roster")
			}
			if v := verdict(t, res, x); !v.OK() {
				t.Errorf("x is the pinned bound: %+v", v)
			}
			if v := verdict(t, res, y); v.Reason != domain.ReasonUntrusted {
				t.Errorf("y is past the pinned bound: reason %q, want %q", v.Reason, domain.ReasonUntrusted)
			}
		})
	}
}
