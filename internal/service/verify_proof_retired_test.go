package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// #501: the tree and equivalent proof keys honor retired keys the caller
// pins. A proof the retired key signed is lent when its commit is the key's
// last_signed or an ancestor of it, refused past the bound and when the bound
// is not in this clone, and never without the pin: pins replace the roster.
func TestVerifyTree_PinnedRetiredKeys(t *testing.T) {
	_, _, newFP := otherKey(t)
	for _, tc := range []struct {
		name    string
		keys    func(f *treeFixture) []string
		bound   func(t *testing.T, f *treeFixture) string // "" pins no retired key
		wantOK  bool
		wantWhy string
	}{
		{"not pinned: refused", func(*treeFixture) []string { return []string{newFP} },
			func(*testing.T, *treeFixture) string { return "" }, false, "not signed by a pinned key"},
		{"bound at P: lent", func(*treeFixture) []string { return []string{newFP} },
			func(_ *testing.T, f *treeFixture) string { return f.p }, true, ""},
		{"bound before P: refused", func(*treeFixture) []string { return []string{newFP} },
			func(t *testing.T, f *treeFixture) string { return gitIn(t, f.dir, "rev-parse", f.p+"^") }, false, "is not its last_signed"},
		{"bound not in this clone: refused", func(*treeFixture) []string { return []string{newFP} },
			func(_ *testing.T, f *treeFixture) string { return strings.Repeat("e", len(f.p)) }, false, "cannot be checked"},
		{"only a retired key pinned, bound at P: lent", func(*treeFixture) []string { return nil },
			func(_ *testing.T, f *treeFixture) string { return f.p }, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTreeFixture(t, treeConfig)
			f.prove(t, "main", nil) // signed by this machine's key: the retired one
			oldFP := f.keys[0]
			f.keys = tc.keys(f)
			if b := tc.bound(t, f); b != "" {
				f.opts.RetiredKeys = []domain.RetiredKey{{Key: oldFP, LastSigned: b}}
			}
			res := f.verify(t)
			if tc.wantOK {
				if !res.Validated || res.ProvenCommit != f.p || res.ProofKey != domain.ProofKeyTree {
					t.Fatalf("want C proven through P: validated %v key %q proven %q; %+v %q",
						res.Validated, res.ProofKey, res.ProvenCommit, res.TreeCandidates, res.TreeRefusal)
				}
				if len(res.RetiredKeys) != 1 || res.RetiredKeys[0].Key != oldFP {
					t.Errorf("the result must name the pinned retired key: %+v", res.RetiredKeys)
				}
				return
			}
			wantRefused(t, res, tc.wantWhy)
		})
	}
}

func TestVerifyEquivalent_PinnedRetiredKeys(t *testing.T) {
	_, _, newFP := otherKey(t)
	for _, tc := range []struct {
		name   string
		bound  func(f *equivFixture) string
		wantOK bool
	}{
		{"bound at the merge result: lent", func(f *equivFixture) string { return f.p }, true},
		{"bound at the PR head, before it: refused", func(f *equivFixture) string { return f.h }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEquivFixture(t, equivConfig, "")
			f.prove(t, f.p, nil)
			oldFP := f.keys[0]
			f.keys = []string{newFP}
			f.opts.RetiredKeys = []domain.RetiredKey{{Key: oldFP, LastSigned: tc.bound(f)}}
			res := f.verify(t)
			if tc.wantOK {
				if !res.Validated || res.ProvenCommit != f.p || res.ProofKey != domain.ProofKeyEquivalent {
					t.Fatalf("want C proven through P: validated %v key %q proven %q; %+v %q",
						res.Validated, res.ProofKey, res.ProvenCommit, res.TreeCandidates, res.TreeRefusal)
				}
				return
			}
			if res.Validated {
				t.Fatalf("lent past the bound through %s", res.ProvenCommit)
			}
			var all []string
			for _, c := range res.TreeCandidates {
				all = append(all, c.Refusals...)
			}
			if !strings.Contains(strings.Join(all, "; "), "is not its last_signed") {
				t.Errorf("refusals %q must name the bound", all)
			}
		})
	}
}

// The bound is read over verified objects, the history the lent proof is
// read from, never through what plain git shows. The bound B is a side
// commit P is not an ancestor of; each case makes plain git's view of B's
// parents differ from B's bytes, and the proof keys must not lend P's proof.
func TestVerifyTree_ARetiredKeysBoundIsReadVerified(t *testing.T) {
	t.Setenv("GIT_NO_REPLACE_OBJECTS", "1")
	_, _, newFP := otherKey(t)
	setup := func(t *testing.T) (f *treeFixture, b string) {
		t.Helper()
		f = newTreeFixture(t, treeConfig)
		f.prove(t, "main", nil)
		oldFP := f.keys[0]
		trunk := gitIn(t, f.dir, "rev-parse", "--abbrev-ref", "HEAD")
		gitIn(t, f.dir, "checkout", "-q", "-b", "side", f.p+"^")
		b = writeCommit(t, f.dir, "side.txt", "side\n", "B: off to the side")
		gitIn(t, f.dir, "checkout", "-q", trunk)
		f.keys = []string{newFP}
		f.opts.RetiredKeys = []domain.RetiredKey{{Key: oldFP, LastSigned: b}}
		wantRefused(t, f.verify(t), "is not its last_signed")
		return f, b
	}

	// A grafts file rewrites B's parents to P without touching an object,
	// so no hash check notices it and every git that reads grafts follows
	// it: the case that shows the bound is not read through plain git.
	t.Run("a graft makes plain git read P as B's ancestor", func(t *testing.T) {
		f, b := setup(t)
		info := filepath.Join(f.dir, ".git", "info")
		if err := os.MkdirAll(info, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(info, "grafts"), []byte(b+" "+f.p+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if within, err := f.svc.Repo().IsAncestor(f.p, b); err != nil || !within {
			t.Fatalf("the fixture is wrong: plain git must follow the graft to P: %v %v", within, err)
		}
		res := f.verify(t)
		if res.Validated {
			t.Fatalf("lent P's proof on a grafted bound: proven %s", res.ProvenCommit)
		}
		wantRefused(t, res, "is not its last_signed")
	})

	// B's loose object swapped for a commit whose parent is P. An older git
	// follows the forged parent; a newer one refuses the object by its hash.
	// Either is the fixture; anything else is not.
	t.Run("a swapped object makes plain git follow it or refuse it", func(t *testing.T) {
		f, b := setup(t)
		forged := strings.TrimSpace(gitIn(t, f.dir, "commit-tree", gitIn(t, f.dir, "rev-parse", b+"^{tree}"), "-p", f.p, "-m", "forged"))
		plantLoose(t, f.dir, b, forged)
		within, err := f.svc.Repo().IsAncestor(f.p, b)
		switch {
		case err == nil && within:
			t.Log("this git follows the forged parent")
		case err != nil && strings.Contains(err.Error(), "hash mismatch"):
			t.Log("this git refuses the swapped object by its hash")
		default:
			t.Fatalf("the fixture is wrong: git must follow the forged parent or refuse the object by its hash: %v %v", within, err)
		}
		res := f.verify(t)
		if res.Validated {
			t.Fatalf("lent P's proof on a forged bound: proven %s", res.ProvenCommit)
		}
		wantRefused(t, res, "cannot be checked")
	})
}

// Review of #502: with no --key, a pinned retired key that signed nothing
// here vouches for nothing: not the commit's own note, not a lent proof.
// It guards the path where the empty --key is no longer refused up front.
func TestVerifyTree_OnlyAnUnrelatedRetiredKeyPinned(t *testing.T) {
	_, _, unrelated := otherKey(t)
	for _, tc := range []struct {
		name    string
		ownNote bool
	}{
		{"a lent proof", false},
		{"the commit's own note", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTreeFixture(t, treeConfig)
			if tc.ownNote {
				f.proveAt(t, f.c, "main", nil)
			} else {
				f.prove(t, "main", nil)
			}
			f.keys = nil
			f.opts.RetiredKeys = []domain.RetiredKey{{Key: unrelated, LastSigned: f.c}}
			res := f.verify(t)
			if res.Validated || res.Trusted {
				t.Fatalf("validated %v trusted %v through %q with only an unrelated retired key pinned", res.Validated, res.Trusted, res.ProvenCommit)
			}
		})
	}
}
