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
			if !res.Wrote || res.Source != f.p {
				t.Fatalf("want C relocated from P, got %+v", res)
			}
			if !slices.Equal(res.NotRechecked, tc.want) {
				t.Fatalf("NotRechecked = %v, want %v", res.NotRechecked, tc.want)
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
