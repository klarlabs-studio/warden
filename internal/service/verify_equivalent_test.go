package service

import (
	"os"
	"path/filepath"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// ADR 0012 (#446): a proof of the merge result M' that a gate built stands
// for the commit M a forge's update-branch makes, when the two differ only in
// their own metadata.

const equivConfig = `commands:
  test: "go test ./..."
  lint: "golangci-lint run ./..."
steps:
  pre_push: [lint, test]
`

// equivFixture is the update-branch shape: H is the PR head on feature, B
// the base (origin/main) that moved on after the fork, P the merge result a
// gate built and proved, and C the forge's merge: P's tree and parents, its
// own metadata, and no note.
type equivFixture struct {
	dir     string
	svc     *Service
	h, b    string
	p, c    string
	keys    []string
	opts    EquivalentOptions
	cParent []string
}

func writeCommit(t *testing.T, dir, name, body, msg string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", name)
	gitIn(t, dir, "commit", "-q", "--no-verify", "-m", msg)
	return gitIn(t, dir, "rev-parse", "HEAD")
}

// newEquivFixture builds the shape with baseConfig committed on main before
// the fork; prConfig, when set, is the PR's own edit of it.
func newEquivFixture(t *testing.T, baseConfig, prConfig string) *equivFixture {
	t.Helper()
	dir, svc := newRepoSvc(t)
	gitIn(t, dir, "branch", "-M", "main")
	commitConfig(t, dir, baseConfig, "chore: adopt warden")

	gitIn(t, dir, "checkout", "-q", "-b", "feature")
	h := writeCommit(t, dir, "feature.txt", "the change\n", "feat: the change")
	if prConfig != "" {
		h = commitConfig(t, dir, prConfig, "chore: the PR edits the config")
	}
	gitIn(t, dir, "checkout", "-q", "main")
	b := writeCommit(t, dir, "main.txt", "main moved on\n", "feat: main moved on")
	gitIn(t, dir, "update-ref", "refs/remotes/origin/main", b)
	gitIn(t, dir, "checkout", "-q", "feature")

	p, conflict, err := svc.Repo().MergeResult(h, b, "Merge branch 'main' into feature")
	if err != nil || conflict {
		t.Fatalf("merge result: %v, conflict %v", err, conflict)
	}
	c, conflict, err := svc.Repo().MergeResult(h, b, "Merge pull request: update branch (the forge)")
	if err != nil || conflict || c == p {
		t.Fatalf("forge merge: %s %v, conflict %v", c, err, conflict)
	}
	pub, _ := svc.SigningKey()
	return &equivFixture{dir: dir, svc: svc, h: h, b: b, p: p, c: c,
		keys: []string{domain.KeyFingerprint(pub)}, cParent: []string{h, b}}
}

// prove writes a signed note on commit, as a gate run on it does, after
// letting mutate adjust the record.
func (f *equivFixture) prove(t *testing.T, commit string, mutate func(rec *domain.RunRecord)) {
	t.Helper()
	rec := attestRecord(commit, "rM")
	if mutate != nil {
		mutate(&rec)
	}
	if err := f.svc.Repo().WriteNote(commit, signAs(t, f.svc, rec)); err != nil {
		t.Fatal(err)
	}
}

func (f *equivFixture) verify(t *testing.T) VerifyResult {
	t.Helper()
	res, err := f.svc.VerifyEquivalent(f.c, f.opts, f.keys...)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestVerifyEquivalent_TheForgesMergeStandsOnTheMergeResultsProof(t *testing.T) {
	f := newEquivFixture(t, equivConfig, "")
	f.prove(t, f.p, nil)

	res := f.verify(t)
	if !res.Validated || !res.Trusted || res.ProofKey != domain.ProofKeyEquivalent || res.ProvenCommit != f.p || res.SHA != f.c {
		t.Fatalf("C: validated %v trusted %v key %q proven %q; refusals %+v %q",
			res.Validated, res.Trusted, res.ProofKey, res.ProvenCommit, res.TreeCandidates, res.TreeRefusal)
	}
	if res.Record == nil || res.Record.CommitSHA != f.p {
		t.Fatal("the result must carry the lent commit's own record, bound to P")
	}

	// The default verify never lends a proof: C has no note of its own.
	if plain, err := f.svc.Verify(f.c, f.keys...); err != nil || plain.Validated {
		t.Fatalf("the commit key accepted another commit's proof: %+v %v", plain, err)
	}
}

// C's own note answers first, under the commit key.
func TestVerifyEquivalent_TheCommitsOwnNoteAnswersFirst(t *testing.T) {
	f := newEquivFixture(t, equivConfig, "")
	f.prove(t, f.c, nil)
	res := f.verify(t)
	if !res.Validated || res.ProofKey != domain.ProofKeyCommit || res.ProvenCommit != f.c {
		t.Fatalf("own note: validated %v key %q proven %q", res.Validated, res.ProofKey, res.ProvenCommit)
	}
}

// With no proof of the same tree there are no candidates: "no proof", which
// reads apart from "refused".
func TestVerifyEquivalent_NoProofIsNotARefusal(t *testing.T) {
	f := newEquivFixture(t, equivConfig, "")
	res := f.verify(t)
	if res.Validated || len(res.TreeCandidates) != 0 || res.TreeRefusal != "" {
		t.Fatalf("no proof: %+v %q", res.TreeCandidates, res.TreeRefusal)
	}
}

// Each of these is a proof that must not stand for C, named.
func TestVerifyEquivalent_RefusesWhatTheRecordDoesNotEarn(t *testing.T) {
	cases := map[string]struct {
		mutate func(rec *domain.RunRecord)
		reason string
	}{
		"an external run": {func(r *domain.RunRecord) {
			r.ExternalRun = &domain.ExternalRunRef{Provider: "github-actions", RunID: "1", Repository: "o/r", Commit: r.CommitSHA}
		},
			"external-run attestation"},
		"an affected scope": {func(r *domain.RunRecord) {
			r.Scope = &domain.RunScope{Version: 1, Kind: domain.SelectionAffected}
		}, "not full-scope"},
		"a re-attestation": {func(r *domain.RunRecord) { r.ReattestedFrom = r.CommitSHA }, "a re-attestation, not a run"},
		"a record of another commit": {func(r *domain.RunRecord) { r.CommitSHA = "0123456789abcdef0123456789abcdef01234567" },
			"does not attest"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newEquivFixture(t, equivConfig, "")
			f.prove(t, f.p, tc.mutate)
			wantRefused(t, f.verify(t), tc.reason)
		})
	}
}

func TestVerifyEquivalent_NeedsAPinnedSigner(t *testing.T) {
	f := newEquivFixture(t, equivConfig, "")
	f.prove(t, f.p, nil)
	f.keys = nil
	wantRefused(t, f.verify(t), "pinned signer")

	f.keys = []string{"SHA256:someone-else"}
	wantRefused(t, f.verify(t), "not signed by a pinned key")
}

// The same tree is not enough: the ordered parents are part of what a gate
// saw (history, the diff against the base, the branch's ancestry).
func TestVerifyEquivalent_RefusesOtherParents(t *testing.T) {
	f := newEquivFixture(t, equivConfig, "")
	tree := gitIn(t, f.dir, "rev-parse", f.c+"^{tree}")
	swapped := gitIn(t, f.dir, "commit-tree", "-p", f.b, "-p", f.h, "-m", "parents the other way round", tree)
	f.prove(t, swapped, nil)
	wantRefused(t, f.verify(t), "parents differ")

	g := newEquivFixture(t, equivConfig, "")
	tree = gitIn(t, g.dir, "rev-parse", g.c+"^{tree}")
	single := gitIn(t, g.dir, "commit-tree", "-p", g.h, "-m", "a squash of the merge", tree)
	g.prove(t, single, nil)
	wantRefused(t, g.verify(t), "parents differ")
}

// A commit that is not a two-parent merge is not what an equivalence covers:
// its "base" is not defined.
func TestVerifyEquivalent_CoversOnlyATwoParentMerge(t *testing.T) {
	f := newEquivFixture(t, equivConfig, "")
	tree := gitIn(t, f.dir, "rev-parse", f.c+"^{tree}")
	f.p = gitIn(t, f.dir, "commit-tree", "-p", f.h, "-m", "squash", tree)
	f.c = gitIn(t, f.dir, "commit-tree", "-p", f.h, "-m", "squash, reworded", tree)
	f.prove(t, f.p, nil)
	wantRefused(t, f.verify(t), "has 1 parent")
}

// A crafted "base" cannot stand in for main: the base parent must be on the
// anchor's first-parent line.
func TestVerifyEquivalent_RefusesABaseOffTheAnchorLine(t *testing.T) {
	f := newEquivFixture(t, equivConfig, "")
	gitIn(t, f.dir, "checkout", "-q", "-b", "side", f.b+"^")
	side := writeCommit(t, f.dir, "side.txt", "not main\n", "feat: a branch posing as main")
	p, _, err := f.svc.Repo().MergeResult(f.h, side, "Merge branch 'side' into feature")
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := f.svc.Repo().MergeResult(f.h, side, "Merge, reworded")
	if err != nil {
		t.Fatal(err)
	}
	f.p, f.c = p, c
	f.prove(t, f.p, nil)
	wantRefused(t, f.verify(t), "not on origin/main's first-parent line")

	// No anchor at all: nothing to measure the base against.
	gitIn(t, f.dir, "update-ref", "-d", "refs/remotes/origin/main")
	wantRefused(t, f.verify(t), "no default branch ref")
}

// A step listed under commit_scoped: reads the commit's own metadata, which is
// exactly what differs between M and M'. The list is read from C's tree (which
// is P's) and from the base, so a PR cannot drop the base's entry.
func TestVerifyEquivalent_RefusesADeclaredCommitScopedStep(t *testing.T) {
	scoped := equivConfig + "commit_scoped: [test]\n"

	f := newEquivFixture(t, scoped, "")
	f.prove(t, f.p, nil)
	wantRefused(t, f.verify(t), "commit-scoped steps: test")

	// The PR drops the declaration; the base still makes it.
	g := newEquivFixture(t, scoped, equivConfig)
	if cfg := gitIn(t, g.dir, "show", g.c+":.warden.yaml"); cfg != equivConfig[:len(equivConfig)-1] {
		t.Fatalf("fixture: C's config must be the PR's, without the declaration: %q", cfg)
	}
	g.prove(t, g.p, nil)
	wantRefused(t, g.verify(t), "commit-scoped steps: test")

	// A declared step that did not run is no obstacle.
	h := newEquivFixture(t, equivConfig+"commit_scoped: [changelog]\n", "")
	h.prove(t, h.p, nil)
	if res := h.verify(t); !res.Validated {
		t.Fatalf("a commit-scoped step that never ran refused reuse: %+v", res.TreeCandidates)
	}
}

func TestVerifyEquivalent_ExcludeRulesOutACandidate(t *testing.T) {
	f := newEquivFixture(t, equivConfig, "")
	f.prove(t, f.p, nil)
	f.opts.Exclude = []string{f.p[:12]}
	wantRefused(t, f.verify(t), "excluded by the caller")

	for _, bad := range []string{"no-such-commit", "", "--all"} {
		f.opts.Exclude = []string{bad}
		if _, err := f.svc.VerifyEquivalent(f.c, f.opts, f.keys...); err == nil {
			t.Errorf("exclusion %q names no commit; it must fail the verify, not be ignored", bad)
		}
	}
}

// A note whose signature does not verify is refused, and so is C when its
// own note is broken: positive evidence of tampering is never papered over.
func TestVerifyEquivalent_BrokenSignatures(t *testing.T) {
	f := newEquivFixture(t, equivConfig, "")
	rec := signAs(t, f.svc, attestRecord(f.p, "rM"))
	rec.StepsRun = append(rec.StepsRun, "edited-after-signing")
	if err := f.svc.Repo().WriteNote(f.p, rec); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, f.verify(t), "signature does not verify")

	g := newEquivFixture(t, equivConfig, "")
	g.prove(t, g.p, nil)
	own := signAs(t, g.svc, attestRecord(g.c, "rC"))
	own.RunID = "edited"
	if err := g.svc.Repo().WriteNote(g.c, own); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, g.verify(t), "own note carries a signature that does not verify")
}
