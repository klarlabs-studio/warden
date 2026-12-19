package service

import (
	"strings"
	"testing"
)

// movedRefFixture is #460's ref attack. main (M) has dropped the tree_safe
// declaration its parent B made, and C' (P's tree, on M) is honestly refused:
// its trusted base M declares nothing. refs/remotes/origin/main is then moved
// back to B, whose objects all verify, and B's declaration is honored.
type movedRefFixture struct {
	*treeFixture
	m, cm string
}

func newMovedRefFixture(t *testing.T) *movedRefFixture {
	t.Helper()
	f := newBaseFixture(t, checkConfig+declareCheckTreeSafe, checkConfig+declareCheckTreeSafe)
	b := strings.TrimSpace(gitIn(t, f.dir, "rev-parse", "refs/remotes/origin/main"))
	cfg := strings.TrimSpace(gitInStdin(t, f.dir, checkConfig, "hash-object", "-w", "--stdin"))
	tree := strings.TrimSpace(gitIn(t, f.dir, "rev-parse", b+"^{tree}"))
	listing := strings.ReplaceAll(gitIn(t, f.dir, "ls-tree", tree), gitIn(t, f.dir, "rev-parse", b+":.warden.yaml"), cfg)
	m := strings.TrimSpace(gitIn(t, f.dir, "commit-tree", strings.TrimSpace(gitInStdin(t, f.dir, listing, "mktree")), "-p", b, "-m", "M: drop tree_safe"))
	cm := strings.TrimSpace(gitIn(t, f.dir, "commit-tree", f.c+"^{tree}", "-p", m, "-m", "C': squashed on M"))
	gitIn(t, f.dir, "update-ref", "refs/remotes/origin/main", m)
	return &movedRefFixture{treeFixture: f, m: m, cm: cm}
}

func (f *movedRefFixture) verifyCM(t *testing.T, opts TreeProofOptions) VerifyResult {
	t.Helper()
	res, err := f.svc.VerifyTreeKeyed(f.cm, opts, f.keys...)
	if err != nil {
		t.Fatalf("VerifyTreeKeyed: %v", err)
	}
	return res
}

func TestVerifyTree_MovedDefaultBranchRef(t *testing.T) {
	f := newMovedRefFixture(t)
	if res := f.verifyCM(t, f.opts); res.Validated {
		t.Fatalf("the fixture is wrong: with origin/main at M the lend must be refused, proven %s", res.ProvenCommit)
	}
	b := strings.TrimSpace(gitIn(t, f.dir, "rev-parse", f.m+"^1"))
	gitIn(t, f.dir, "update-ref", "refs/remotes/origin/main", b)

	t.Run("read from the ref, the answer says so", func(t *testing.T) {
		res := f.verifyCM(t, f.opts)
		// Without a pin the ref is all warden has: what it can do is say
		// which input answered, never present it as verified.
		if res.AnchorCommit != b || res.AnchorSource != "ref refs/remotes/origin/main" {
			t.Errorf("anchor = %s from %q, want %s from the ref", res.AnchorCommit, res.AnchorSource, b)
		}
	})
	t.Run("a caller-pinned anchor is the one judged", func(t *testing.T) {
		opts := f.opts
		opts.TrustedAnchor = f.m
		res := f.verifyCM(t, opts)
		if res.Validated {
			t.Fatalf("lent through a moved origin/main although the caller pinned M: proven %s", res.ProvenCommit)
		}
		if res.AnchorCommit != f.m || res.AnchorSource != "caller" {
			t.Errorf("anchor = %s from %q, want M from the caller", res.AnchorCommit, res.AnchorSource)
		}
	})
}

// A pinned anchor must be a full object id naming a commit that verifies.
func TestVerifyTree_PinnedAnchorMustBeACommit(t *testing.T) {
	f := newMovedRefFixture(t)
	for name, pin := range map[string]string{
		"short id":  f.m[:12],
		"a ref":     "main",
		"a tree":    strings.TrimSpace(gitIn(t, f.dir, "rev-parse", f.m+"^{tree}")),
		"not found": strings.Repeat("e", len(f.m)),
		// An annotated tag's own id peels to M, but it is not M: a pin names
		// the commit itself, so what was judged is what was pinned.
		"an annotated tag on M": annotatedTag(t, f.dir, f.m),
	} {
		t.Run(name, func(t *testing.T) {
			opts := f.opts
			opts.TrustedAnchor = pin
			res, err := f.svc.VerifyTreeKeyed(f.cm, opts, f.keys...)
			if err == nil && res.Validated {
				t.Fatalf("validated with anchor %q", pin)
			}
			if err == nil && !strings.Contains(res.TreeRefusal, "trusted anchor") {
				t.Errorf("want the anchor named in the refusal, got %q", res.TreeRefusal)
			}
		})
	}
}

// The push base: from the remote branch ref unless pinned; a pinned base
// must be an ancestor of the commit, and the answer names its source.
func TestVerifyTree_PushBase(t *testing.T) {
	f := newBaseFixture(t, checkConfig+declareCheckTreeSafe, checkConfig+declareCheckTreeSafe)
	base := strings.TrimSpace(gitIn(t, f.dir, "rev-parse", "refs/remotes/origin/main"))

	res, err := f.svc.VerifyTreeKeyed(f.c, f.opts, f.keys...)
	if err != nil || !res.Validated {
		t.Fatalf("the fixture is wrong: %v %+v %q", err, res.TreeCandidates, res.TreeRefusal)
	}
	if res.PushBaseCommit != base || res.PushBaseSource != "ref refs/remotes/origin/main" {
		t.Errorf("push base = %s from %q, want %s from origin/main", res.PushBaseCommit, res.PushBaseSource, base)
	}

	opts := f.opts
	opts.PushBase = base
	if res = mustVerify(t, f, opts); !res.Validated || res.PushBaseSource != "caller" {
		t.Errorf("pinning the honest base: validated %v, source %q", res.Validated, res.PushBaseSource)
	}

	opts.PushBase = f.p // not an ancestor of C
	if res = mustVerify(t, f, opts); res.Validated || !strings.Contains(res.TreeRefusal, "push base") {
		t.Errorf("a push base that is not an ancestor: validated %v, refusal %q", res.Validated, res.TreeRefusal)
	}
}

func mustVerify(t *testing.T, f *treeFixture, opts TreeProofOptions) VerifyResult {
	t.Helper()
	res, err := f.svc.VerifyTreeKeyed(f.c, opts, f.keys...)
	if err != nil {
		t.Fatalf("VerifyTreeKeyed: %v", err)
	}
	return res
}

// The equivalent key takes the same anchor pin (#460): the base parent must
// be on the pinned commit's first-parent line, whatever origin/main says.
func TestVerifyEquivalent_PinnedAnchor(t *testing.T) {
	f := newEquivFixture(t, equivConfig, "")
	f.prove(t, f.p, nil)
	if res := f.verify(t); !res.Validated || res.AnchorSource != "ref refs/remotes/origin/main" {
		t.Fatalf("the fixture is wrong: validated %v, anchor from %q, %+v %q", res.Validated, res.AnchorSource, res.TreeCandidates, res.TreeRefusal)
	}

	f.opts.TrustedAnchor = f.b
	if res := f.verify(t); !res.Validated || res.AnchorCommit != f.b || res.AnchorSource != "caller" {
		t.Errorf("pinned at the base: validated %v, anchor %s from %q, %q", res.Validated, res.AnchorCommit, res.AnchorSource, res.TreeRefusal)
	}

	// The head is not on any default branch line: pinned there, the base
	// parent is not on the anchor's line, and nothing is lent.
	f.opts.TrustedAnchor = f.h
	if res := f.verify(t); res.Validated {
		t.Errorf("lent with the anchor pinned off the reviewed line: proven %s", res.ProvenCommit)
	}
}
