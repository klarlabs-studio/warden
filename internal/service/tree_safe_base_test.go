package service

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// #440: `tree_safe:` widens reuse, so a change must not be able to declare it
// for itself. It is honored only as the trusted base commits it (the
// target branch before the change), exactly as trusted_keys and forge policy
// are read from the base. `commit_scoped:` only narrows, so the change's own
// list still counts, on top of the base's.

// historyScript reads git history: its verdict on the PR head says nothing
// about the squash commit, whatever any config claims about it.
const historyScript = "#!/bin/sh\ngit log -1 --format=%s | grep -q '^feat'\n"

// checkConfig runs the history-reading script as an opaque step.
const checkConfig = `commands:
  test: "go test ./..."
  check: "./scripts/check.sh"
steps:
  pre_push: [test, check]
`

const declareCheckTreeSafe = "tree_safe: [check]\n"

// newBaseFixture builds the squash-merge shape against a remote: B is the
// base branch's tip (origin/main) with baseConfig, P the PR head on a feature
// branch with prConfig, and C the squash commit on the base branch, whose
// parent is B and whose tree is P's. P carries a tree-scoped proof.
func newBaseFixture(t *testing.T, baseConfig, prConfig string) *treeFixture {
	t.Helper()
	dir, svc := newRepoSvc(t)
	svc.toolchain = stubToolchain{}
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scripts", "check.sh"), []byte(historyScript), 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "scripts/check.sh")
	base := commitConfig(t, dir, baseConfig, "chore: adopt warden")
	gitIn(t, dir, "update-ref", "refs/remotes/origin/main", base)

	gitIn(t, dir, "checkout", "-q", "-b", "feature")
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "f.txt")
	p := commitConfig(t, dir, prConfig, "feat: add f")
	c := gitIn(t, dir, "commit-tree", p+"^{tree}", "-p", base, "-m", "squashed everything")

	pub, _ := svc.SigningKey()
	f := &treeFixture{dir: dir, svc: svc, p: p, c: c,
		opts: TreeProofOptions{Branch: "main", Runner: "kiln/netrun"},
		keys: []string{domain.KeyFingerprint(pub)}}
	f.prove(t, "main", func(rec *domain.RunRecord) {
		rec.StepsRun = []domain.StepName{"test", "check"}
	})
	return f
}

func TestTreeSafeFromBase_VerifyTree(t *testing.T) {
	cases := []struct {
		name       string
		baseConfig string
		prConfig   string
		setup      func(t *testing.T, f *treeFixture)
		// reason is the refusal verify must name; "" means C is accepted.
		reason string
	}{
		{
			name:       "a PR declaring its own history-reading step tree-safe gets no reuse",
			baseConfig: checkConfig,
			prConfig:   checkConfig + declareCheckTreeSafe,
			reason:     "commit-scoped steps: check",
		},
		{
			name:       "the same declaration on the base is honored",
			baseConfig: checkConfig + declareCheckTreeSafe,
			prConfig:   checkConfig + declareCheckTreeSafe,
		},
		{
			name:       "the PR narrowing with commit_scoped is honored",
			baseConfig: checkConfig + declareCheckTreeSafe,
			prConfig:   checkConfig + "commit_scoped: [check]\n",
			reason:     "commit-scoped steps: check",
		},
		{
			name:       "the PR dropping the declaration is honored",
			baseConfig: checkConfig + declareCheckTreeSafe,
			prConfig:   checkConfig,
			reason:     "commit-scoped steps: check",
		},
		{
			name:       "the PR cannot drop a commit_scoped entry the base made",
			baseConfig: checkConfig + declareCheckTreeSafe + "commit_scoped: [test]\n",
			prConfig:   checkConfig + declareCheckTreeSafe,
			reason:     "commit-scoped steps: test",
		},
		{
			name:       "a declaration made for one command does not cover the PR's replacement",
			baseConfig: checkConfig + declareCheckTreeSafe,
			prConfig:   strings.Replace(checkConfig, "./scripts/check.sh", "./scripts/other.sh", 1) + declareCheckTreeSafe,
			reason:     "commit-scoped steps: check",
		},
		{
			name:       "an unreadable base configuration refuses reuse",
			baseConfig: "steps: [\n",
			prConfig:   checkConfig + declareCheckTreeSafe,
			reason:     "trusted base",
		},
		{
			name:       "an unreadable base refuses even a gate with nothing to declare",
			baseConfig: "steps: [\n",
			prConfig:   treeOnlyConfig,
			reason:     "trusted base",
		},
		{
			name:       "with no remote base, no declaration is honored",
			baseConfig: checkConfig + declareCheckTreeSafe,
			prConfig:   checkConfig + declareCheckTreeSafe,
			setup: func(t *testing.T, f *treeFixture) {
				gitIn(t, f.dir, "update-ref", "-d", "refs/remotes/origin/main")
			},
			reason: "commit-scoped steps: check",
		},
		{
			name:       "a squash already on the base branch is judged by the branch before it",
			baseConfig: checkConfig,
			prConfig:   checkConfig + declareCheckTreeSafe,
			setup: func(t *testing.T, f *treeFixture) {
				gitIn(t, f.dir, "update-ref", "refs/remotes/origin/main", f.c)
			},
			reason: "commit-scoped steps: check",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newBaseFixture(t, tc.baseConfig, tc.prConfig)
			if tc.setup != nil {
				tc.setup(t, f)
			}
			res := f.verify(t)
			if tc.reason == "" {
				if !res.Validated || res.ProvenCommit != f.p {
					t.Fatalf("a declaration on the base was not honored: %q %+v", res.TreeRefusal, res.TreeCandidates)
				}
				return
			}
			wantRefused(t, res, tc.reason)
		})
	}
}

// An orphan history shares nothing with the base branch: it has no trusted
// side, so its own declaration cannot count however it is arranged.
func TestTreeSafeFromBase_OrphanHistoryVouchesForNothing(t *testing.T) {
	f := newBaseFixture(t, checkConfig+declareCheckTreeSafe, checkConfig+declareCheckTreeSafe)
	orphanP := gitIn(t, f.dir, "commit-tree", f.p+"^{tree}", "-m", "feat: orphan root")
	orphanC := gitIn(t, f.dir, "commit-tree", f.p+"^{tree}", "-p", orphanP, "-m", "on top")
	f.p, f.c = orphanP, orphanC
	f.prove(t, "main", func(rec *domain.RunRecord) { rec.StepsRun = []domain.StepName{"test", "check"} })
	wantRefused(t, f.verify(t), "commit-scoped steps: check")
}

func TestTreeSafeFromBase_Reattest(t *testing.T) {
	cases := []struct {
		name       string
		baseConfig string
		prConfig   string
		want       []domain.StepName // NotRechecked
	}{
		{"a PR declaring its own step tree-safe is refused", checkConfig, checkConfig + declareCheckTreeSafe, []domain.StepName{"check"}},
		{"the same declaration on the base is honored", checkConfig + declareCheckTreeSafe, checkConfig + declareCheckTreeSafe, nil},
		{"the PR narrowing with commit_scoped is honored", checkConfig + declareCheckTreeSafe, checkConfig + "commit_scoped: [check]\n", []domain.StepName{"check"}},
		{"an unreadable base carries nothing", "steps: [\n", checkConfig + declareCheckTreeSafe, []domain.StepName{"test", "check"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newBaseFixture(t, tc.baseConfig, tc.prConfig)
			res, err := f.svc.Reattest(f.c, false)
			if err != nil {
				t.Fatal(err)
			}
			// ADR 0013: with commit-scoped steps and no re-run, nothing is
			// written; the verify assertions below read the partial note an
			// older warden wrote.
			if wrote := len(tc.want) == 0; res.Wrote != wrote || res.Source != f.p {
				t.Fatalf("want C relocated from P (written: %v), got %+v", wrote, res)
			}
			if !slices.Equal(res.NotRechecked, tc.want) {
				t.Fatalf("NotRechecked = %v, want %v", res.NotRechecked, tc.want)
			}
			if !res.Wrote {
				writeLegacyPartialFor(t, f.svc, f.p, f.c)
			}
			v, err := f.svc.Verify(f.c, f.keys...)
			if err != nil {
				t.Fatal(err)
			}
			if wantProven := len(tc.want) == 0; v.Validated != wantProven || res.Proven() != wantProven {
				t.Fatalf("verify validated %v, reattest proven %v; want %v (NotRechecked %v)", v.Validated, res.Proven(), wantProven, v.NotRechecked)
			}
		})
	}
}

// rebaseFixture is a rebase-merge of a two-commit PR: P1 adds the
// declaration, P2 the feature; the forge replays them onto origin/main as C1
// and C2. C2's first parent C1 carries the PR's own declaration, so C2's base
// alone would vouch for it. P2 carries a tree-scoped proof.
func newRebaseFixture(t *testing.T, landed bool) (f *treeFixture, base, c1 string) {
	t.Helper()
	dir, svc := newRepoSvc(t)
	svc.toolchain = stubToolchain{}
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scripts", "check.sh"), []byte(historyScript), 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "scripts/check.sh")
	base = commitConfig(t, dir, checkConfig, "chore: adopt warden")
	gitIn(t, dir, "update-ref", "refs/remotes/origin/main", base)
	gitIn(t, dir, "checkout", "-q", "-b", "feature")
	p1 := commitConfig(t, dir, checkConfig+declareCheckTreeSafe, "chore: declare check tree-safe")
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "f.txt")
	gitIn(t, dir, "commit", "-q", "--no-verify", "-m", "feat: add f")
	p2 := gitIn(t, dir, "rev-parse", "HEAD")
	// The forge replays the series as new commits: its own committer. With the
	// PR's identity, message and (on a fast runner) second, commit-tree would
	// recreate P1 and P2 byte for byte, and C2 would simply be P2.
	forge := []string{"-c", "user.name=forge", "-c", "user.email=forge-ci"}
	c1 = gitIn(t, dir, append(forge, "commit-tree", p1+"^{tree}", "-p", base, "-m", "chore: declare check tree-safe")...)
	c2 := gitIn(t, dir, append(forge, "commit-tree", p2+"^{tree}", "-p", c1, "-m", "feat: add f")...)
	if c1 == p1 || c2 == p2 {
		t.Fatal("fixture: a rebase-merge must land new commits, not the PR's own")
	}
	if landed {
		gitIn(t, dir, "update-ref", "refs/remotes/origin/main", c2)
	}
	pub, _ := svc.SigningKey()
	f = &treeFixture{dir: dir, svc: svc, p: p2, c: c2,
		opts: TreeProofOptions{Branch: "main", Runner: "kiln/netrun"},
		keys: []string{domain.KeyFingerprint(pub)}}
	f.prove(t, "main", func(rec *domain.RunRecord) { rec.StepsRun = []domain.StepName{"test", "check"} })
	return f, base, c1
}

// A declaration may not apply to the series that introduces it, however the
// series lands.
func TestTreeSafeFromBase_RebaseMergedSeriesCannotVouchForItself(t *testing.T) {
	for _, landed := range []bool{true, false} {
		t.Run(map[bool]string{true: "after the push", false: "before the push"}[landed], func(t *testing.T) {
			f, _, _ := newRebaseFixture(t, landed)
			wantRefused(t, f.verify(t), "commit-scoped steps: check")

			res, err := f.svc.Reattest(f.c, false)
			if err != nil {
				t.Fatal(err)
			}
			if res.Source != f.p || !slices.Equal(res.NotRechecked, []domain.StepName{"check"}) || res.Proven() {
				t.Fatalf("want C2 relocated from P2 with check not re-checked, got %+v", res)
			}
			if v, _ := f.svc.Verify(f.c, f.keys...); v.Validated {
				t.Fatal("verify accepted C2 on the strength of its own series' declaration")
			}
		})
	}
}

// The refusal says which base refused the declaration, not only that the
// step is commit-scoped.
func TestTreeSafeFromBase_RefusalNamesWhy(t *testing.T) {
	f, base, _ := newRebaseFixture(t, true)
	wantRefused(t, f.verify(t), "tree_safe check not honored: the trusted base "+shortSHA(base))

	g := newBaseFixture(t, checkConfig+declareCheckTreeSafe, checkConfig+declareCheckTreeSafe)
	gitIn(t, g.dir, "update-ref", "-d", "refs/remotes/origin/main")
	wantRefused(t, g.verify(t), "no default branch ref")
}

func TestTreeSafeFromBase_RangeVerifyAndDoctor(t *testing.T) {
	f, base, c1 := newRebaseFixture(t, true)
	writeLegacyPartialFor(t, f.svc, f.p, f.c)
	res, err := f.svc.VerifyRange(base, f.c, RangeVerifyOptions{TrustedKeys: f.keys})
	if err != nil {
		t.Fatal(err)
	}
	var got *domain.CommitVerdict
	for i := range res.Commits {
		if res.Commits[i].SHA == f.c {
			got = &res.Commits[i]
		}
	}
	if got == nil || got.Reason != domain.ReasonNotRechecked || !slices.Equal(got.NotRechecked, []domain.StepName{"check"}) {
		t.Fatalf("C2 verdict = %+v, want %s naming check (C1 %s is inside the range, the untrusted side)", got, domain.ReasonNotRechecked, shortSHA(c1))
	}
	st := f.svc.classify(f.c, domain.TrustAnchor{})
	if !slices.Equal(st.NotRechecked, []domain.StepName{"check"}) {
		t.Fatalf("doctor classify(C2).NotRechecked = %v, want [check]", st.NotRechecked)
	}
	// Each says why, as verify-tree does, not only which step.
	wantWhy(t, "range verdict", got.NotRecheckedWhy, "tree_safe check not honored: the trusted base "+shortSHA(base))
	wantWhy(t, "doctor", st.NotRecheckedWhy, "tree_safe check not honored: the trusted base "+shortSHA(base))
}

func wantWhy(t *testing.T, surface string, why []string, want string) {
	t.Helper()
	for _, w := range why {
		if strings.Contains(w, want) {
			return
		}
	}
	t.Errorf("%s: why = %q, want one containing %q", surface, why, want)
}

// A range gate judges against its own BASE, not origin/main: a release
// branch that declares tree_safe is honored by a gate of that branch, though
// the default branch has never declared it.
func TestTreeSafeFromBase_RangeGateUsesItsOwnBase(t *testing.T) {
	f := newBaseFixture(t, checkConfig, checkConfig+declareCheckTreeSafe)
	// Re-shape: the release base R declares; P and the squash C sit on R.
	gitIn(t, f.dir, "checkout", "-q", "-b", "release", "refs/remotes/origin/main")
	release := commitConfig(t, f.dir, checkConfig+declareCheckTreeSafe, "chore: release branch declares check")
	gitIn(t, f.dir, "checkout", "-q", "-b", "rfeature")
	if err := os.WriteFile(filepath.Join(f.dir, "r.txt"), []byte("r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, f.dir, "add", "r.txt")
	gitIn(t, f.dir, "commit", "-q", "--no-verify", "-m", "feat: r")
	f.p = gitIn(t, f.dir, "rev-parse", "HEAD")
	f.c = gitIn(t, f.dir, "commit-tree", f.p+"^{tree}", "-p", release, "-m", "squashed")
	f.prove(t, "main", func(rec *domain.RunRecord) { rec.StepsRun = []domain.StepName{"test", "check"} })
	// A re-attestation that names nothing as not re-checked, as an older
	// warden writes it: what it carries is recomputed by each verifier, so
	// the anchor the verifier uses is what this test observes. (`reattest`
	// itself judges against origin/main, and a verifier never subtracts from
	// the list a note names.)
	src, _ := f.svc.Repo().ReadNote(f.p)
	re := *src
	re.CommitSHA, re.ReattestedFrom, re.CarriedOriginal, re.TreeScope = f.c, f.p, src.Root(), nil
	if err := f.svc.Repo().WriteNote(f.c, signAs(t, f.svc, re)); err != nil {
		t.Fatal(err)
	}

	res, err := f.svc.VerifyRange(release, f.c, RangeVerifyOptions{TrustedKeys: f.keys})
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK() {
		t.Fatalf("a gate of the release branch must honor the release base's declaration: %+v", res.Failures())
	}
	// Judged against origin/main, which never declared it, the same note is
	// not a proof.
	if v, _ := f.svc.Verify(f.c, f.keys...); v.Validated {
		t.Fatal("verify against origin/main honored a declaration origin/main never made")
	}
}

// The trusted base is the remote's default branch and nothing else. The
// branch under test is the change itself: an author's earlier push to it is
// no more reviewed than the commit being verified, so it never stands in for
// a missing default branch, however --branch is spelled.
func TestTreeSafeFromBase_DefaultBranchOnly(t *testing.T) {
	t.Run("a feature branch is not its own trusted base", func(t *testing.T) {
		// The repro: no origin/HEAD, main or master; the author's earlier push
		// P1 adds the declaration; P2 and C sit on P1 with the same tree.
		f := newBaseFixture(t, checkConfig, checkConfig)
		gitIn(t, f.dir, "update-ref", "-d", "refs/remotes/origin/main")
		gitIn(t, f.dir, "checkout", "-q", "feature")
		p1 := commitConfig(t, f.dir, checkConfig+declareCheckTreeSafe, "chore: declare check tree-safe")
		gitIn(t, f.dir, "update-ref", "refs/remotes/origin/feature", p1)
		if err := os.WriteFile(filepath.Join(f.dir, "g.txt"), []byte("g\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		gitIn(t, f.dir, "add", "g.txt")
		gitIn(t, f.dir, "commit", "-q", "--no-verify", "-m", "feat: g")
		f.p = gitIn(t, f.dir, "rev-parse", "HEAD")
		f.c = gitIn(t, f.dir, "commit-tree", f.p+"^{tree}", "-p", p1, "-m", "feat: g, again")
		f.opts.Branch = "feature"
		f.prove(t, "feature", func(rec *domain.RunRecord) { rec.StepsRun = []domain.StepName{"test", "check"} })
		res := f.verify(t)
		wantRefused(t, res, "commit-scoped steps: check")
		wantRefused(t, res, "no default branch ref")

		if r, err := f.svc.Reattest(f.c, false); err != nil || r.Proven() || !slices.Equal(r.NotRechecked, []domain.StepName{"check"}) {
			t.Fatalf("reattest must not carry check on a feature branch's own declaration: %+v %v", r, err)
		}
	})
	t.Run("a default branch other than main is named by origin/HEAD", func(t *testing.T) {
		f := newBaseFixture(t, checkConfig+declareCheckTreeSafe, checkConfig+declareCheckTreeSafe)
		base := gitIn(t, f.dir, "rev-parse", "refs/remotes/origin/main")
		gitIn(t, f.dir, "update-ref", "-d", "refs/remotes/origin/main")
		gitIn(t, f.dir, "update-ref", "refs/remotes/origin/trunk", base)
		f.opts.Branch = "trunk"
		f.prove(t, "trunk", func(rec *domain.RunRecord) { rec.StepsRun = []domain.StepName{"test", "check"} })
		wantRefused(t, f.verify(t), "git remote set-head origin")

		gitIn(t, f.dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk")
		if res := f.verify(t); !res.Validated {
			t.Fatalf("origin/HEAD names trunk, which declares check: %q %+v", res.TreeRefusal, res.TreeCandidates)
		}
	})
	t.Run("a feature ref carrying the declaration does not outrank origin/main", func(t *testing.T) {
		f := newBaseFixture(t, checkConfig, checkConfig+declareCheckTreeSafe)
		gitIn(t, f.dir, "update-ref", "refs/remotes/origin/feature", f.p)
		f.opts.Branch = "feature"
		f.prove(t, "feature", func(rec *domain.RunRecord) { rec.StepsRun = []domain.StepName{"test", "check"} })
		wantRefused(t, f.verify(t), "commit-scoped steps: check")
	})
}

// newMergeFixture lands a PR as a merge commit M = merge(B, X): P1 adds
// baseConfig's declaration change (prConfig), X the feature on top of P1. M is
// origin/main. X is in origin/main, but only through M's second parent, so
// X's first parent P1 is the PR's own commit, not the base branch.
func newMergeFixture(t *testing.T, baseConfig, prConfig string) (f *treeFixture, base, p1, x, m string) {
	t.Helper()
	dir, svc := newRepoSvc(t)
	svc.toolchain = stubToolchain{}
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scripts", "check.sh"), []byte(historyScript), 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "scripts/check.sh")
	base = commitConfig(t, dir, baseConfig, "chore: adopt warden")
	gitIn(t, dir, "checkout", "-q", "-b", "feature")
	p1 = commitConfig(t, dir, prConfig, "chore: declare check tree-safe")
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "f.txt")
	gitIn(t, dir, "commit", "-q", "--no-verify", "-m", "feat: add f")
	x = gitIn(t, dir, "rev-parse", "HEAD")
	m = gitIn(t, dir, "-c", "user.name=forge", "-c", "user.email=forge-ci",
		"commit-tree", x+"^{tree}", "-p", base, "-p", x, "-m", "Merge pull request #1")
	gitIn(t, dir, "update-ref", "refs/remotes/origin/main", m)
	pub, _ := svc.SigningKey()
	f = &treeFixture{dir: dir, svc: svc,
		opts: TreeProofOptions{Branch: "main", Runner: "kiln/netrun"},
		keys: []string{domain.KeyFingerprint(pub)}}
	return f, base, p1, x, m
}

// A commit reached through a merge's second parent is not on the base
// branch's line: its base is where its history meets that line (B), not its
// own first parent (the PR's P1).
func TestTreeSafeFromBase_MergeCommitSecondParent(t *testing.T) {
	t.Run("a merged PR's commit cannot vouch for itself", func(t *testing.T) {
		f, base, p1, x, _ := newMergeFixture(t, checkConfig, checkConfig+declareCheckTreeSafe)
		// Y: a sibling of X on P1, same tree, proven.
		f.p = gitIn(t, f.dir, "commit-tree", x+"^{tree}", "-p", p1, "-m", "feat: add f (again)")
		f.c = x
		f.prove(t, "main", func(rec *domain.RunRecord) { rec.StepsRun = []domain.StepName{"test", "check"} })

		wantRefused(t, f.verify(t), "the trusted base "+shortSHA(base))
		res, err := f.svc.Reattest(f.c, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Source != f.p || res.Proven() || !slices.Equal(res.NotRechecked, []domain.StepName{"check"}) {
			t.Fatalf("want X relocated from Y with check not re-checked, got %+v", res)
		}
		wantWhy(t, "reattest", res.RecheckWhy, "the trusted base "+shortSHA(base))
		writeLegacyPartialFor(t, f.svc, f.p, f.c)
		v, _ := f.svc.Verify(f.c, f.keys...)
		if v.Validated {
			t.Fatal("verify accepted X on the strength of its own PR's declaration")
		}
		wantWhy(t, "verify", v.RecheckWhy, "the trusted base "+shortSHA(base))
		if r := NotRecheckedReason(f.c, v.NotRechecked, v.RecheckWhy...); !strings.Contains(r, "not honored") {
			t.Errorf("the one-line reason drops why: %q", r)
		}
	})
	t.Run("the base's declaration still counts for a merge-commit landing", func(t *testing.T) {
		f, _, _, x, m := newMergeFixture(t, checkConfig+declareCheckTreeSafe, checkConfig+declareCheckTreeSafe+"# unchanged by the PR\n")
		f.p, f.c = x, m
		f.prove(t, "main", func(rec *domain.RunRecord) { rec.StepsRun = []domain.StepName{"test", "check"} })
		if res := f.verify(t); !res.Validated {
			t.Fatalf("M from X, both based on B which declares check: %q %+v", res.TreeRefusal, res.TreeCandidates)
		}
	})
}

// Accepted limit (ADR 0010 §5): a declaration is about a step's command, and
// the tree binds the script, but a PR that edits a script the base already
// declares tree_safe keeps reuse. Keeping such scripts reviewed is the repo
// author's job. This test documents the limit; it is not a goal.
func TestTreeSafeFromBase_EditingADeclaredScriptKeepsReuse(t *testing.T) {
	dir, svc := newRepoSvc(t)
	svc.toolchain = stubToolchain{}
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scripts", "check.sh"), []byte("#!/bin/sh\ntest -f go.mod\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "scripts/check.sh")
	base := commitConfig(t, dir, checkConfig+declareCheckTreeSafe, "chore: adopt warden")
	gitIn(t, dir, "update-ref", "refs/remotes/origin/main", base)
	gitIn(t, dir, "checkout", "-q", "-b", "feature")
	if err := os.WriteFile(filepath.Join(dir, "scripts", "check.sh"), []byte(historyScript), 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "scripts/check.sh")
	gitIn(t, dir, "commit", "-q", "--no-verify", "-m", "feat: check reads history now")
	p := gitIn(t, dir, "rev-parse", "HEAD")
	c := gitIn(t, dir, "commit-tree", p+"^{tree}", "-p", base, "-m", "squashed")
	pub, _ := svc.SigningKey()
	f := &treeFixture{dir: dir, svc: svc, p: p, c: c,
		opts: TreeProofOptions{Branch: "main", Runner: "kiln/netrun"},
		keys: []string{domain.KeyFingerprint(pub)}}
	f.prove(t, "main", func(rec *domain.RunRecord) { rec.StepsRun = []domain.StepName{"test", "check"} })
	if res := f.verify(t); !res.Validated {
		t.Fatalf("the documented limit changed: an edited, base-declared script is now refused (%+v); update ADR 0010 §5 and the CHANGELOG", res.TreeCandidates)
	}
}
