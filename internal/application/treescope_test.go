package application

import (
	"context"
	"slices"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// fakeToolchain answers probes from a fixed table and records what it was
// asked, so a test can tell a default run never probed anything.
type fakeToolchain struct {
	asked       []string
	platform    string
	operator    string
	operatorErr error
}

func (f *fakeToolchain) OperatorConfig() (string, error) {
	if f.operatorErr != nil {
		return "", f.operatorErr
	}
	if f.operator == "" {
		return "sha256:operator", nil
	}
	return f.operator, nil
}

func (f *fakeToolchain) Probe(names []string) []domain.ToolProbe {
	f.asked = append(f.asked, names...)
	out := make([]domain.ToolProbe, 0, len(names))
	for _, n := range names {
		out = append(out, domain.ToolProbe{Name: n, Path: "/usr/bin/" + n, Digest: "sha256:" + n})
	}
	return out
}

func (f *fakeToolchain) Platform() string {
	if f.platform == "" {
		return "linux/amd64"
	}
	return f.platform
}

func treeCfg(commands map[string]string, steps ...domain.StepName) domain.Config {
	cfg := sequentialCfg(steps...)
	cfg.Commands = commands
	return cfg
}

func treeRunner(t *testing.T, cfg domain.Config) (*Runner, *fakeGit, *fakeToolchain) {
	t.Helper()
	r, git := timedRunner(t, cfg, &fakeKernel{}, newSteppingClock(nil))
	tc := &fakeToolchain{}
	r.Toolchain = tc
	r.Signer = newFakeSigner(t)
	r.Settings.RunnerID = "kiln/netrun"
	return r, git, tc
}

var tidyCommands = map[string]string{"test": "go test ./...", "lint": "golangci-lint run ./..."}

// Default behavior is unchanged: without the tree proof key the note has no
// scope and nothing is probed.
func TestRunner_DefaultProofKeyWritesNoTreeScope(t *testing.T) {
	r, git, tc := treeRunner(t, treeCfg(tidyCommands, "test", "lint"))

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if git.note.TreeScope != nil {
		t.Fatalf("a commit-keyed run wrote a tree scope: %+v", git.note.TreeScope)
	}
	if len(tc.asked) != 0 {
		t.Errorf("a commit-keyed run probed the toolchain: %v", tc.asked)
	}
	if res.TreeScopeNotice != "" {
		t.Errorf("a commit-keyed run printed a tree-scope notice: %q", res.TreeScopeNotice)
	}
}

func TestRunner_TreeProofKeyWritesASignedScope(t *testing.T) {
	cfg := treeCfg(tidyCommands, "test", "lint")
	r, git, _ := treeRunner(t, cfg)
	r.Settings.ProofKey = domain.ProofKeyTree
	r.Settings.RunnerID = "kiln/netrun"
	git.trees = map[string]string{"sha1": "tree-abc"}

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	scope := git.note.TreeScope
	if scope == nil {
		t.Fatalf("no tree scope (notice %q)", res.TreeScopeNotice)
	}
	if scope.Version != domain.TreeScopeVersion || scope.Tree != "tree-abc" {
		t.Errorf("scope = version %d tree %q, want %d tree-abc", scope.Version, scope.Tree, domain.TreeScopeVersion)
	}
	if !git.note.VerifySignature() || !git.note.TreeScopeSigned() {
		t.Fatal("the record and its scope must both verify under the record's key")
	}
	fp := scope.Fingerprint
	if fp.Runner != "kiln/netrun" || fp.Platform != "linux/amd64" || fp.WardenVersion != r.Settings.Version {
		t.Errorf("fingerprint = %+v", fp)
	}
	var names []string
	for _, tool := range fp.Tools {
		names = append(names, tool.Name)
	}
	if !slices.Equal(names, []string{"go", "golangci-lint", "sh"}) {
		t.Errorf("probed tools = %v, want go, golangci-lint and the shell", names)
	}
	want, err := ComputeFingerprint(r.policyFor(t, cfg), r.Settings.Version, "kiln/netrun", &fakeToolchain{})
	if err != nil {
		t.Fatal(err)
	}
	if mm := want.Mismatches(fp); len(mm) != 0 {
		t.Errorf("the recorded fingerprint is not the one verify recomputes: %v", mm)
	}
	if len(scope.CommitScoped) != 0 || res.TreeScopeNotice != "" {
		t.Errorf("a tree-pure gate: commit-scoped %v, notice %q", scope.CommitScoped, res.TreeScopeNotice)
	}
}

// policyFor resolves cfg the way the runner did for its pre-push run.
func (r *Runner) policyFor(t *testing.T, cfg domain.Config) domain.ResolvedPolicy {
	t.Helper()
	diff, err := r.diffForRisk(domain.PrePush, "main", cfg.PR.Base)
	if err != nil {
		t.Fatal(err)
	}
	return EffectivePolicy(cfg, domain.PrePush, "main", diff)
}

func TestRunner_TreeScopeRecordsCommitScopedSteps(t *testing.T) {
	cmds := map[string]string{"test": "go test ./...", "lint": "git log -1 --format=%B | commitlint"}
	r, git, _ := treeRunner(t, treeCfg(cmds, "test", "lint"))
	r.Settings.ProofKey = domain.ProofKeyTree

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if git.note.TreeScope == nil || !slices.Equal(git.note.TreeScope.CommitScoped, []domain.StepName{"lint"}) {
		t.Fatalf("scope = %+v, want lint listed as commit-scoped", git.note.TreeScope)
	}
	if res.Outcome != domain.OutcomePassed {
		t.Fatalf("outcome = %s: a commit-scoped step must not change the verdict", res.Outcome)
	}
	if !strings.Contains(res.TreeScopeNotice, "not reusable") || !strings.Contains(res.TreeScopeNotice, "lint") {
		t.Errorf("notice = %q, want it to say the proof is not reusable because of lint", res.TreeScopeNotice)
	}
}

// One signature per push from an SSH signer (ADR 0009 §3): the scope is not
// written, and the run says so.
func TestRunner_TreeScopeNeedsTheLocalKey(t *testing.T) {
	r, git, _ := treeRunner(t, treeCfg(tidyCommands, "test", "lint"))
	r.Settings.ProofKey = domain.ProofKeyTree
	signer := &countingSigner{fakeSigner: newFakeSigner(t), algorithm: domain.AlgorithmSSH}
	r.Signer = signer

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if git.note.TreeScope != nil {
		t.Fatal("an SSH-signed run wrote a tree scope")
	}
	if signer.calls != 1 {
		t.Errorf("the SSH signer was asked %d times, want 1", signer.calls)
	}
	if !strings.Contains(res.TreeScopeNotice, "SSH") {
		t.Errorf("notice = %q, want it to name the SSH signer", res.TreeScopeNotice)
	}
}

func TestRunner_TreeScopeNotWrittenForAnUnsignedRecord(t *testing.T) {
	r, git, _ := treeRunner(t, treeCfg(tidyCommands, "test", "lint"))
	r.Settings.ProofKey = domain.ProofKeyTree
	r.Signer = nil

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if git.note.TreeScope != nil {
		t.Fatal("an unsigned record carries a tree scope")
	}
	if !strings.Contains(res.TreeScopeNotice, "unsigned") {
		t.Errorf("notice = %q", res.TreeScopeNotice)
	}
}

func TestRunner_TreeScopeNotWrittenWithoutAToolchainProbe(t *testing.T) {
	r, git, _ := treeRunner(t, treeCfg(tidyCommands, "test", "lint"))
	r.Settings.ProofKey = domain.ProofKeyTree
	r.Toolchain = nil

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if git.note.TreeScope != nil || res.TreeScopeNotice == "" {
		t.Fatalf("scope %+v, notice %q: an unobserved toolchain must not be fingerprinted", git.note.TreeScope, res.TreeScopeNotice)
	}
}

// The runner identity is the only cover for what the probe cannot see, so an
// empty one records no scope rather than a scope that any runner matches.
func TestRunner_TreeScopeNeedsARunnerIdentity(t *testing.T) {
	r, git, _ := treeRunner(t, treeCfg(tidyCommands, "test", "lint"))
	r.Settings.ProofKey = domain.ProofKeyTree
	r.Settings.RunnerID = ""

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if git.note.TreeScope != nil || !strings.Contains(res.TreeScopeNotice, "runner") {
		t.Fatalf("scope %+v, notice %q: want no scope and a notice naming the runner", git.note.TreeScope, res.TreeScopeNotice)
	}
}

type fakeReuseJudge struct {
	obstacles []string
	asked     []string
}

func (j *fakeReuseJudge) ReuseObstacles(_ domain.ResolvedPolicy, sha, branch string) []string {
	j.asked = append(j.asked, sha+"@"+branch)
	return j.obstacles
}

// #440: the run must not call a proof reusable on the strength of the
// commit's own tree_safe declaration; it asks the same judge verify uses, and
// without one it honors no declaration.
func TestRunner_TreeScopeNoticeJudgesDeclarationsLikeVerify(t *testing.T) {
	cmds := map[string]string{"test": "go test ./...", "check": "./scripts/check.sh"}
	cfg := treeCfg(cmds, "test", "check")
	cfg.TreeSafe = []string{"check"}

	t.Run("without a judge, the commit's own declaration is not honored", func(t *testing.T) {
		r, _, _ := treeRunner(t, cfg)
		r.Settings.ProofKey = domain.ProofKeyTree
		res, err := r.Run(context.Background(), domain.PrePush)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(res.TreeScopeNotice, "not reusable") || !strings.Contains(res.TreeScopeNotice, "check") {
			t.Errorf("notice = %q, want check named as blocking reuse", res.TreeScopeNotice)
		}
	})
	t.Run("the judge decides", func(t *testing.T) {
		for _, tc := range []struct {
			obstacles  []string
			wantNotice bool
		}{{nil, false}, {[]string{"tree_safe check not honored: the trusted base abc does not declare it"}, true}} {
			r, _, _ := treeRunner(t, cfg)
			r.Settings.ProofKey = domain.ProofKeyTree
			judge := &fakeReuseJudge{obstacles: tc.obstacles}
			r.Reuse = judge
			res, err := r.Run(context.Background(), domain.PrePush)
			if err != nil {
				t.Fatal(err)
			}
			if len(judge.asked) != 1 {
				t.Fatalf("judge asked %v, want once", judge.asked)
			}
			if got := res.TreeScopeNotice != ""; got != tc.wantNotice {
				t.Errorf("obstacles %v: notice %q", tc.obstacles, res.TreeScopeNotice)
			}
		}
	})
}
