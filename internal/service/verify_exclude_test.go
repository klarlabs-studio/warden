package service

import (
	"strings"
	"testing"
)

// #443: with a pinned note object the only candidate is the commit the note
// attests. Excluding it lends nothing, and never falls through to another
// candidate's proof, published or not.
func TestVerifyTreePinned_ExcludingThePinnedCommitLendsNothing(t *testing.T) {
	f := newTreeFixture(t, treeConfig)
	p2 := commit(t, f.dir, f.svc, "P2: another commit with the same tree")
	f.prove(t, "main", nil)
	f.proveAt(t, p2, "main", nil)
	a := noteObject(t, f.dir, f.p)

	f.opts.Exclude = []string{f.p}
	res := f.verifyPinned(t, a)
	wantRefused(t, res, excludedByCaller)
	if res.ProvenCommit != "" || len(res.TreeCandidates) != 1 || res.TreeCandidates[0].Commit != f.p {
		t.Errorf("a pinned verify judges only the pinned note's commit: proven %q, candidates %+v", res.ProvenCommit, res.TreeCandidates)
	}

	f.opts.Exclude = []string{p2}
	if res := f.verifyPinned(t, a); !res.Validated || res.ProvenCommit != f.p {
		t.Errorf("excluding another commit leaves the pinned one: validated %v, proven %q, %+v", res.Validated, res.ProvenCommit, res.TreeCandidates)
	}
}

// #443 x #457: an exclusion is read hash-verified. An object store serving
// other bytes under the excluded commit's id fails the verify.
func TestVerifyTree_AnExcludedCommitIsReadVerified(t *testing.T) {
	f := newTreeFixture(t, treeConfig)
	f.prove(t, "main", nil)
	empty := strings.TrimSpace(gitInStdin(t, f.dir, "", "mktree"))
	forgeCommitOver(t, f.dir, f.p, empty)
	f.opts.Exclude = []string{f.p}
	res, err := f.svc.VerifyTreeKeyed(f.c, f.opts, f.keys...)
	if err == nil {
		t.Fatalf("an excluded commit whose bytes are another commit was accepted: validated %v, %+v", res.Validated, res.TreeCandidates)
	}
	if !strings.Contains(err.Error(), "does not hash to its id") {
		t.Errorf("the error must name the forged object: %v", err)
	}
}

// #443 x #457: excluding one candidate does not loosen the checks on the
// ones still judged. P is excluded and P2's commit object is forged (same
// tree, other bytes): P2 is refused, nothing is lent.
func TestVerifyTree_ExcludeKeepsTheRemainingCandidatesVerified(t *testing.T) {
	f := newTreeFixture(t, treeConfig)
	p2 := commit(t, f.dir, f.svc, "P2: another commit with the same tree")
	f.prove(t, "main", nil)
	f.proveAt(t, p2, "main", nil)
	forgeCommitOver(t, f.dir, p2, strings.TrimSpace(gitIn(t, f.dir, "rev-parse", p2+"^{tree}")))

	f.opts.Exclude = []string{f.p}
	res, err := f.svc.VerifyTreeKeyed(f.c, f.opts, f.keys...)
	if err == nil && res.Validated {
		t.Fatalf("lent %s through a forged commit object once P was excluded", res.ProvenCommit)
	}
	wantForgedObjectNamed(t, err, res)
}
