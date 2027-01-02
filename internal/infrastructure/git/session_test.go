package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// #459: inside a VerifiedSession every verified walk shares one view. The
// answers must be the ones each walk gives in a view of its own.
func TestVerifiedSession_AgreesWithAViewPerWalk(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			h := newHistory(t, format)
			type answers struct {
				base1, base2 string
				fork         string
				forkFound    bool
				changed      int
			}
			ask := func() answers {
				t.Helper()
				var a answers
				var err error
				if a.base1, err = h.r.VerifiedMergeBaseOf(h.feat, h.main1); err != nil {
					t.Fatal(err)
				}
				if a.fork, a.forkFound, err = h.r.MainlineFork(h.merg, h.main1); err != nil {
					t.Fatal(err)
				}
				stats, err := h.r.VerifiedDiffStatsBetween(h.base, h.feat)
				if err != nil {
					t.Fatal(err)
				}
				a.changed = stats.FilesTouched*100000 + stats.LinesChanged
				if a.base2, err = h.r.VerifiedMergeBaseOf(h.merg, h.base); err != nil {
					t.Fatal(err)
				}
				return a
			}
			alone := ask()
			end := h.r.VerifiedSession()
			shared := ask()
			end()
			if alone != shared {
				t.Errorf("a shared view answered %+v, a view per walk %+v", shared, alone)
			}
			if alone.base1 == "" || alone.changed == 0 {
				t.Fatalf("the fixture is wrong: %+v", alone)
			}
		})
	}
}

// One view per session: walks after the first copy only what is new, and
// the view is removed when the session ends.
func TestVerifiedSession_OneViewCopiedOnceAndRemoved(t *testing.T) {
	h := newHistory(t, "sha1")
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	views := func() int {
		t.Helper()
		m, err := filepath.Glob(filepath.Join(tmp, "warden-verified-*"))
		if err != nil {
			t.Fatal(err)
		}
		return len(m)
	}
	end := h.r.VerifiedSession()
	if _, err := h.r.VerifiedMergeBaseOf(h.merg, h.base); err != nil {
		t.Fatal(err)
	}
	s := h.r.currentSession()
	copied := len(s.view.written)
	if _, err := h.r.VerifiedMergeBaseOf(h.feat, h.main1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.r.MainlineFork(h.merg, h.main1); err != nil {
		t.Fatal(err)
	}
	if got := len(s.view.written); got != copied {
		t.Errorf("later walks over the same history copied %d more objects", got-copied)
	}
	if n := views(); n != 1 {
		t.Errorf("%d views during the session, want 1", n)
	}
	end()
	if n := views(); n != 0 {
		t.Errorf("%d views left after the session ended", n)
	}
	if h.r.currentSession() != nil {
		t.Error("the session outlived its end")
	}
}

// A walk that fails may leave a commit in the view without its history, and a
// later walk would then read "no merge base" from a gap (#456). The first
// failure refuses every later walk of the session.
func TestVerifiedSession_AFailedWalkRefusesTheRest(t *testing.T) {
	c := newChain(t)
	if base, err := c.r.VerifiedMergeBaseOf(c.b, c.f); err != nil || base == "" {
		t.Fatalf("the fixture is wrong: alone, B and F have a merge base: %q %v", base, err)
	}
	if err := os.Remove(loosePath(c.r.Dir, c.m1)); err != nil {
		t.Fatal(err)
	}
	end := c.r.VerifiedSession()
	defer end()
	if _, err := c.r.VerifiedMergeBaseOf(c.m2, c.f); err == nil {
		t.Fatal("the fixture is wrong: with M1 missing the walk must fail")
	}
	_, err := c.r.VerifiedMergeBaseOf(c.b, c.f)
	if err == nil || !strings.Contains(err.Error(), "earlier verified walk") {
		t.Errorf("a walk after a failed one must be refused, got %v", err)
	}
}

// A shared view answers every walk as a view of its own would: a failed walk
// costs the view, which may hold a commit without its history, and the next
// walk builds a new one. Inside a VerifiedSession the session's rule holds.
func TestSharedView_AFailedWalkDoesNotRefuseTheNext(t *testing.T) {
	c := newChain(t)
	alone, err := c.r.VerifiedMergeBaseOf(c.b, c.f)
	if err != nil || alone == "" {
		t.Fatalf("the fixture is wrong: alone, B and F have a merge base: %q %v", alone, err)
	}
	if err := os.Remove(loosePath(c.r.Dir, c.m1)); err != nil {
		t.Fatal(err)
	}
	end := c.r.SharedView()
	defer end()
	if _, err := c.r.VerifiedMergeBaseOf(c.m2, c.f); err == nil {
		t.Fatal("the fixture is wrong: with M1 missing the walk must fail")
	}
	if base, err := c.r.VerifiedMergeBaseOf(c.b, c.f); err != nil || base != alone {
		t.Errorf("after a failed walk: %q %v, alone %q", base, err, alone)
	}
	// The failed walk's history is not reused: asked again, it fails again.
	if _, err := c.r.VerifiedMergeBaseOf(c.m2, c.f); err == nil {
		t.Error("the walk over the missing commit was answered from a partial view")
	}
}

func TestSharedView_InsideASessionKeepsItsRule(t *testing.T) {
	c := newChain(t)
	if err := os.Remove(loosePath(c.r.Dir, c.m1)); err != nil {
		t.Fatal(err)
	}
	outer := c.r.VerifiedSession()
	defer outer()
	defer c.r.SharedView()()
	if _, err := c.r.VerifiedMergeBaseOf(c.m2, c.f); err == nil {
		t.Fatal("the fixture is wrong: with M1 missing the walk must fail")
	}
	if _, err := c.r.VerifiedMergeBaseOf(c.b, c.f); err == nil || !strings.Contains(err.Error(), "earlier verified walk") {
		t.Errorf("a walk after a failed one must be refused, got %v", err)
	}
}

// Sessions nest: an inner end leaves the outer session's view in place.
func TestVerifiedSession_Nests(t *testing.T) {
	h := newHistory(t, "sha1")
	outer := h.r.VerifiedSession()
	inner := h.r.VerifiedSession()
	if _, err := h.r.VerifiedMergeBaseOf(h.feat, h.main1); err != nil {
		t.Fatal(err)
	}
	inner()
	s := h.r.currentSession()
	if s == nil || s.view == nil {
		t.Fatal("an inner end closed the outer session")
	}
	outer()
	if h.r.currentSession() != nil {
		t.Error("the outer end did not close the session")
	}
}

// #471 review: in a shared view, one walk reaching the shallow boundary
// must not make a later walk over histories that never cross it refuse.
// Whether "no merge base" is trustworthy depends on the two commits' own
// ancestry, not on what earlier walks of the verify copied.
func TestVerifiedSession_ShallowIsJudgedPerWalk(t *testing.T) {
	c := newChain(t)
	if err := os.WriteFile(filepath.Join(c.r.Dir, ".git", "shallow"), c.shallowListing(t), 0o644); err != nil {
		t.Fatal(err)
	}
	root := func(content string) string {
		t.Helper()
		blob := writeBlob(t, c.r.Dir, content)
		mk := gitCmd(c.r.Dir, "mktree")
		mk.Stdin = strings.NewReader("100644 blob " + blob + "\to.txt\n")
		tree, err := mk.Output()
		if err != nil {
			t.Fatal(err)
		}
		out, err := gitCmd(c.r.Dir, "-c", "user.name=warden-test", "-c", "user.email=warden-test@invalid", "commit-tree", strings.TrimSpace(string(tree)), "-m", content).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	o, p := root("orphan o\n"), root("orphan p\n")

	end := c.r.VerifiedSession()
	defer end()
	if got, err := c.r.VerifiedMergeBaseOf(c.m2, c.m1); err != nil || got != c.m1 {
		t.Fatalf("merge base of M2 and the shallow M1 = %q, %v; want M1", got, err)
	}
	if got, err := c.r.VerifiedMergeBaseOf(o, p); err != nil || got != "" {
		t.Fatalf("two unrelated roots after a walk that reached the boundary = %q, %v; want no merge base, no error", got, err)
	}
	if _, err := c.r.VerifiedMergeBaseOf(c.m2, c.f); err == nil || !strings.Contains(err.Error(), "shallow") {
		t.Fatalf("M2 and F, cut short at M1, must still refuse in the same session: %v", err)
	}
}

// #471 review: the dependency-free adapter is a by-value copy of the Repo.
// It must not carry the parent's verify session: its walks would join (and
// a failure poison) a session it never opened, and copying the field
// outside sessionsMu races with VerifiedSession.
func TestDependencyFreeCopyCarriesNoSession(t *testing.T) {
	c := newChain(t)
	a := NewAdapter(c.r)
	end := c.r.VerifiedSession()
	defer end()
	if c.r.currentSession() == nil {
		t.Fatal("the fixture is wrong: no session open")
	}
	if s := a.dependencyFree().repo.currentSession(); s != nil {
		t.Fatal("the dependency-free copy shares the verify session it did not open")
	}
	if c.r.currentSession() == nil {
		t.Fatal("making the copy closed the parent's session")
	}
}

// #472 review (mutant Sh2): when the view cannot list a commit's history,
// reachesShallow must fail, not report "no shallow commit": that would let
// a "no merge base" cut short at the boundary pass as the gate's own
// no-common-ancestor case.
func TestReachesShallow_FailsWhenTheHistoryCannotBeListed(t *testing.T) {
	c := newChain(t)
	if err := os.WriteFile(filepath.Join(c.r.Dir, ".git", "shallow"), c.shallowListing(t), 0o644); err != nil {
		t.Fatal(err)
	}
	v, err := c.r.openVerifiedView()
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	// M2 was never copied into this view, so rev-list cannot walk it.
	cut, err := v.reachesShallow(c.m2)
	if err == nil {
		t.Fatalf("reachesShallow over a history the view cannot list = (%v, nil); want an error", cut)
	}
}
