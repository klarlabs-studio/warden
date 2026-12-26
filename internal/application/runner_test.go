package application

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

// --- fakes ------------------------------------------------------------------

type fakeWorktree struct {
	dir       string
	headSHA   string
	removed   bool
	diffSince string
	mu        sync.Mutex
	clones    []*fakeWorktree // clones minted by Clone, for isolation assertions
	cloneErr  error
	// onClone, when set, runs at the start of every Clone: the stand-in for
	// the time a clone takes.
	onClone func()
	// index stands in for `git write-tree`; treeStates counts TreeState calls,
	// so a test can assert an unprofiled run never captures any.
	index      string
	treeStates int
	// snapshots are handed out in order by ChangeSnapshot (the last one
	// repeats); snapshotCalls counts them, so a test can assert none was taken.
	snapshots     []domain.WorktreeSnapshot
	snapshotCalls int
}

func (w *fakeWorktree) ChangeSnapshot() (domain.WorktreeSnapshot, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.snapshotCalls++
	if len(w.snapshots) == 0 {
		return domain.WorktreeSnapshot{Head: w.headSHA}, nil
	}
	i := min(w.snapshotCalls-1, len(w.snapshots)-1)
	return w.snapshots[i], nil
}

func (w *fakeWorktree) Dir() string                 { return w.dir }
func (w *fakeWorktree) HeadSHA() (string, error)    { return w.headSHA, nil }
func (w *fakeWorktree) TrackedDirty() (bool, error) { return w.diffSince != "", nil }
func (w *fakeWorktree) DiffSince() (string, error)  { return w.diffSince, nil }
func (w *fakeWorktree) Remove() error               { w.removed = true; return nil }
func (w *fakeWorktree) TreeState() (domain.TreeState, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.treeStates++
	return domain.TreeState{Head: w.headSHA, Index: w.index, Unstaged: w.diffSince}, nil
}
func (w *fakeWorktree) Clone(bool) (Worktree, error) {
	if w.onClone != nil {
		w.onClone()
	}
	if w.cloneErr != nil {
		return nil, w.cloneErr
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	c := &fakeWorktree{dir: fmt.Sprintf("%s-clone%d", w.dir, len(w.clones)), headSHA: w.headSHA}
	w.clones = append(w.clones, c)
	return c, nil
}

type fakeGit struct {
	localNote *domain.RunRecord // kept local by a gate started by hand
	gitDir    string
	root      string
	branch    string
	branchErr error
	head      string
	// headFailAfter, when positive, makes HeadSHA fail on every call after
	// that many — HEAD read at seed time, then lost before the note is bound.
	headFailAfter   int
	headCalls       int
	pushed          bool
	pushForce       domain.PushForce
	rewritesHistory bool
	rewritesErr     error
	// rewritesAt scripts RewritesRemoteAt per commit; a commit absent from it
	// answers like the branch (rewritesHistory).
	rewritesAt  map[string]bool
	spanBase    string
	spanBaseErr error
	// spanTrailers scripts SpanTrailers per "base..head" key; a missing key
	// reads as commits with no trailers. spanTrailerReads records each read.
	spanTrailers     map[string][]domain.CommitTrailers
	spanTrailersErr  error
	spanTrailerReads []string
	// unmergedRemote is work that exists only on the remote — a colleague's
	// commits on a shared branch, which a force-push would destroy.
	unmergedRemote    []string
	unmergedRemoteErr error
	notesPushed       bool
	pushNotesErr      error
	// afterPushNotes runs after a notes push: the stand-in for what happens
	// while warden publishes (a cancellation, another writer).
	afterPushNotes func()
	// headAfterFF moves HEAD after a successful fast-forward: a commit made
	// in the checkout while the gate finishes.
	headAfterFF   string
	anchorsPushed []string
	anchorErr     error
	anchored      []string
	wroteNote     bool
	writeNoteErr  error
	note          domain.RunRecord
	ffErr         error
	mergeBaseErr  error
	// diffBases records every base DiffStats was asked for, in order. The
	// fallback bug was invisible precisely because nothing asserted on this:
	// the old double ignored its argument and answered the same stats for any
	// base, including the "" that made the real one measure the index.
	diffBases        []string
	mergeBaseRefs    []string
	mergeBaseErrFor  map[string]error
	defaultBranchRef string
	defaultBranchErr error
	emptyTree        string
	wt               *fakeWorktree
	// trees scripts CommitTree; ancestors scripts the noted first-parent
	// history FullScopeAnchor walks, nearest first; anchorSearches records
	// every rev a search started from.
	trees          map[string]string
	ancestors      []AnchorCandidate
	anchorSearches []string
	// self scripts the note already on the checked commit (NotedCommit).
	self       *AnchorCandidate
	anchorErr2 error
	// seededAt records the revision each pre-push worktree was seeded at;
	// mergeBasesOf and diffsBetween record the commit-relative questions a
	// run of Settings.Commit asks, as "commit ref" and "base..commit".
	seededAt     []string
	mergeBasesOf []string
	diffsBetween []string
}

func (g *fakeGit) MergeBaseOf(commit, ref string) (string, error) {
	g.mergeBasesOf = append(g.mergeBasesOf, commit+" "+ref)
	return "base", nil
}

func (g *fakeGit) DiffStatsBetween(base, commit string) (domain.DiffStats, error) {
	g.diffsBetween = append(g.diffsBetween, base+".."+commit)
	return domain.DiffStats{FilesTouched: 1, LinesChanged: 2, Paths: []string{"main.txt"}}, nil
}

func (g *fakeGit) Root() string                   { return g.root }
func (g *fakeGit) CurrentBranch() (string, error) { return g.branch, g.branchErr }
func (g *fakeGit) HeadSHA() (string, error) {
	g.headCalls++
	if g.headFailAfter > 0 && g.headCalls > g.headFailAfter {
		return "", errors.New("HEAD unreadable")
	}
	return g.head, nil
}

// GitDir returns gitDir, empty by default. An empty git dir is a supported
// state — it disables build-cache reuse, which is an optimization a run must
// behave identically without.
func (g *fakeGit) GitDir() (string, error) { return g.gitDir, nil }

// MergeBase is ref-aware so a test can model the shape of a real first push:
// the branch's OWN remote ref does not resolve, while the integration ref does.
// mergeBaseErr keeps its blanket meaning (nothing resolves).
func (g *fakeGit) MergeBase(ref string) (string, error) {
	g.mergeBaseRefs = append(g.mergeBaseRefs, ref)
	if g.mergeBaseErr != nil {
		return "", g.mergeBaseErr
	}
	if err, ok := g.mergeBaseErrFor[ref]; ok {
		return "", err
	}
	return "base", nil
}

// DiffStats mirrors the real contract: an empty base is an error, not a mode
// that quietly measures the index. The double used to accept "" and answer as
// though it were a real range, which is why no test caught a fallback that
// passed "" on every first push.
func (g *fakeGit) DiffStats(base string) (domain.DiffStats, error) {
	g.diffBases = append(g.diffBases, base)
	if base == "" {
		return domain.DiffStats{}, errors.New("diff stats: empty base")
	}
	return domain.DiffStats{FilesTouched: 1, LinesChanged: 2, Paths: []string{"web/app.ts"}}, nil
}

// DefaultBranchRef is the remote's default head; "" with an error models a repo
// that has none (a fresh clone with no origin/HEAD).
func (g *fakeGit) DefaultBranchRef(string) (string, error) {
	return g.defaultBranchRef, g.defaultBranchErr
}

func (g *fakeGit) EmptyTree() (string, error) {
	if g.emptyTree == "" {
		return "4b825dc642cb6eb9a060e54bf8d69288fbee4904", nil
	}
	return g.emptyTree, nil
}
func (g *fakeGit) StagedDiffStats() (domain.DiffStats, error)  { return domain.DiffStats{}, nil }
func (g *fakeGit) SeedWorktreeFromHead(bool) (Worktree, error) { return g.wt, nil }
func (g *fakeGit) SeedWorktreeFromBranch(ref string, _ bool) (Worktree, error) {
	g.seededAt = append(g.seededAt, ref)
	return g.wt, nil
}

// FastForwardTo moves HEAD to sha, as the real branch move does, and then
// to headAfterFF when a test scripts a commit landing in between.
func (g *fakeGit) FastForwardTo(_, sha, _ string) error {
	if g.ffErr != nil {
		return g.ffErr
	}
	g.head = sha
	if g.headAfterFF != "" {
		g.head = g.headAfterFF
	}
	return nil
}
func (g *fakeGit) Push(_, _ string, force domain.PushForce) error {
	g.pushed = true
	g.pushForce = force
	return nil
}

// PushRewritesHistory scripts whether the branch needs a force; rewrites is
// false by default, so existing tests exercise the ordinary fast-forward path.
func (g *fakeGit) PushRewritesHistory(string, string) (bool, error) {
	return g.rewritesHistory, g.rewritesErr
}

func (g *fakeGit) RewritesRemoteAt(_, _, sha string) (bool, error) {
	if v, ok := g.rewritesAt[sha]; ok {
		return v, nil
	}
	return g.rewritesHistory, g.rewritesErr
}

// PushSpanBase scripts the commit the push starts from; "" (the default) means
// the run claims no span, matching a first push with nothing behind it.
func (g *fakeGit) PushSpanBase(string, string) (string, error) {
	return g.spanBase, g.spanBaseErr
}

func (g *fakeGit) SpanTrailers(base, head string) ([]domain.CommitTrailers, error) {
	key := base + ".." + head
	g.spanTrailerReads = append(g.spanTrailerReads, key)
	return g.spanTrailers[key], g.spanTrailersErr
}

// UnmergedRemoteCommits scripts commits present only on the remote. Empty (the
// default) means a force discards nothing but our own pre-rewrite history.
func (g *fakeGit) UnmergedRemoteCommits(string, string) ([]string, error) {
	return g.unmergedRemote, g.unmergedRemoteErr
}

func (g *fakeGit) WriteNote(_ string, rec domain.RunRecord) error {
	if g.writeNoteErr != nil {
		return g.writeNoteErr
	}
	g.wroteNote = true
	g.note = rec
	return nil
}
func (g *fakeGit) AnchorAttested(sha string) error { g.anchored = append(g.anchored, sha); return nil }

// CommitTree answers from trees, defaulting to "tree-<rev>".
func (g *fakeGit) CommitTree(rev string) (string, error) {
	if t, ok := g.trees[rev]; ok {
		return t, nil
	}
	return "tree-" + rev, nil
}

// FullScopeAnchor walks ancestors in order, offering each noted one.
func (g *fakeGit) FullScopeAnchor(remote, rev string, limit int, accept func(AnchorCandidate) bool) (AnchorCandidate, bool, error) {
	g.anchorSearches = append(g.anchorSearches, rev)
	if g.anchorErr2 != nil {
		return AnchorCandidate{}, false, g.anchorErr2
	}
	for i, c := range g.ancestors {
		if i >= limit {
			break
		}
		if accept(c) {
			return c, true, nil
		}
	}
	return AnchorCandidate{}, false, nil
}

// NotedCommit answers from self, the note scripted on the checked commit.
func (g *fakeGit) NotedCommit(sha string) (AnchorCandidate, bool, error) {
	if g.self != nil && g.self.SHA == sha {
		return *g.self, true, nil
	}
	return AnchorCandidate{}, false, nil
}
func (g *fakeGit) WriteLocalNote(_ string, rec domain.RunRecord) error {
	g.localNote = &rec
	return g.writeNoteErr
}
func (g *fakeGit) PromoteLocalNote(string, string) error {
	if g.localNote == nil {
		return errors.New("no local note")
	}
	g.wroteNote, g.note = true, *g.localNote
	return nil
}
func (g *fakeGit) PushNotes(string, ...string) error {
	if g.afterPushNotes != nil {
		defer g.afterPushNotes()
	}
	if g.pushNotesErr != nil {
		return g.pushNotesErr
	}
	g.notesPushed = true
	return nil
}
func (g *fakeGit) PushAnchor(_, sha string) error {
	g.anchorsPushed = append(g.anchorsPushed, sha)
	return g.anchorErr
}

// fakeKernel scripts step outcomes and invokes the push closure on approval,
// mirroring how the real axi-backed kernel resolves the write-external gate.
type fakeKernel struct {
	outcomes map[domain.StepName]domain.StepStatus
	// results, when it has an entry for a step, is returned verbatim instead
	// of a bare result built from outcomes.
	results  map[domain.StepName]domain.StepResult
	push     PushFunc
	approved bool
	execErr  error
	// during, when set, runs as each validation step executes: the stand-in
	// for what a step does to the worktrees while it runs.
	during func(domain.StepName)
	// ran records the validation steps executed, in order.
	ran []domain.StepName
	// batchErr fails ExecuteBatch when it reaches a step, after the steps
	// before it finished: an infrastructure error mid-batch.
	batchErr map[domain.StepName]error
}

func (k *fakeKernel) Execute(_ context.Context, step domain.StepName) (StepOutcome, error) {
	if k.execErr != nil && step != domain.StepPush {
		return StepOutcome{}, k.execErr
	}
	if step == domain.StepPush {
		return StepOutcome{NeedsApproval: true, SessionID: "s1"}, nil
	}
	k.ran = append(k.ran, step)
	if k.during != nil {
		k.during(step)
	}
	if res, ok := k.results[step]; ok {
		return StepOutcome{Result: res}, nil
	}
	status := k.outcomes[step]
	if status == "" {
		status = domain.StepPass
	}
	return StepOutcome{Result: domain.StepResult{Step: step, Status: status}}, nil
}

func (k *fakeKernel) ExecuteBatch(ctx context.Context, steps []domain.StepName, onFinish func(domain.StepName, StepOutcome)) ([]StepOutcome, error) {
	outcomes := make([]StepOutcome, 0, len(steps))
	for _, step := range steps {
		if err := k.batchErr[step]; err != nil {
			return nil, err
		}
		out, err := k.Execute(ctx, step)
		if err != nil {
			return nil, err
		}
		if onFinish != nil {
			onFinish(step, out)
		}
		outcomes = append(outcomes, out)
	}
	return outcomes, nil
}

func (k *fakeKernel) Approve(ctx context.Context, _, _, _ string) (StepOutcome, error) {
	k.approved = true
	if _, err := k.push(ctx); err != nil {
		return StepOutcome{}, err
	}
	return StepOutcome{Result: domain.StepResult{Step: domain.StepPush, Status: domain.StepPass}}, nil
}

func (k *fakeKernel) Reject(context.Context, string, string, string) (StepOutcome, error) {
	return StepOutcome{}, nil
}

func (k *fakeKernel) Finalize() (string, []domain.EvidenceEntry, error) {
	return "root", []domain.EvidenceEntry{{Kind: "x", Hash: "root"}}, nil
}

type fakeFactory struct{ kernel *fakeKernel }

func (f *fakeFactory) New(_ domain.ResolvedPolicy, _ StepContext, _ *[]domain.Finding, push PushFunc) (Kernel, error) {
	f.kernel.push = push
	return f.kernel, nil
}

type fakeApprover struct{ approve bool }

func (a fakeApprover) Approve(context.Context, ApprovalRequest) (Decision, error) {
	return Decision{Approved: a.approve, Principal: "test"}, nil
}

// fakeForge records EnsurePR/Comment calls and returns a scripted PR.
type fakeForge struct {
	available    bool
	called       bool
	pr           domain.PRInfo
	err          error
	commentBody  string
	commentCount int
	statuses     []publishedStatus
	statusErr    error
}

// publishedStatus is one PublishStatus call, recorded so a test can assert
// what the gate told the forge.
type publishedStatus struct {
	sha, state, context, description string
}

func (f *fakeForge) Available() bool { return f.available }
func (f *fakeForge) EnsurePR(context.Context, string, string) (domain.PRInfo, error) {
	f.called = true
	return f.pr, f.err
}
func (f *fakeForge) PublishStatus(_ context.Context, sha, state, statusContext, description string) error {
	f.statuses = append(f.statuses, publishedStatus{sha, state, statusContext, description})
	return f.statusErr
}
func (f *fakeForge) Comment(_ context.Context, _, body string) error {
	f.commentCount++
	f.commentBody = body
	return nil
}
func (f *fakeForge) Checks(context.Context, string) (domain.CIStatus, error) {
	return domain.CIStatus{}, nil
}

// fakeConfigs is an in-memory ConfigRepository, so the runner test depends on
// no filesystem or YAML parser.
type fakeConfigs struct {
	cfg domain.Config
	err error
}

func (f fakeConfigs) Load() (domain.Config, error) { return f.cfg, f.err }

// --- helpers ----------------------------------------------------------------

func newRunner(t *testing.T, git *fakeGit, kernel *fakeKernel, approver Approver, cfg domain.Config) *Runner {
	t.Helper()
	return &Runner{
		Git:      git,
		Configs:  fakeConfigs{cfg: cfg},
		Kernels:  &fakeFactory{kernel: kernel},
		Approver: approver,
		Settings: Settings{Version: "test", Remote: "origin"},
		Now:      func() time.Time { return time.Unix(0, 0).UTC() },
		NewID:    func() string { return "run_test" },
		// An empty environment: the test process may itself run under an
		// agent harness, whose markers must not leak into the run.
		Environ: func() []string { return nil },
	}
}

// --- tests ------------------------------------------------------------------

// prePushCfg is the baseline domain Config: pre-push runs test then lint.
func prePushCfg() domain.Config {
	return domain.Config{
		Hooks: domain.HookConfig{PrePush: true},
		Steps: map[string][]domain.StepName{"pre_push": {"test", "lint"}},
	}
}

// approvalCfg adds a rule that forces the approval gate on branch main.
func approvalCfg() domain.Config {
	cfg := prePushCfg()
	cfg.Rules = []domain.Rule{{
		Match: domain.Match{Branch: "main"},
		Then:  domain.Then{RequireApproval: boolPtr(true)},
	}}
	return cfg
}

func boolPtr(b bool) *bool { return &b }

// fakeSigner signs with a real ed25519 key so the written record actually
// verifies, exercising the runner's key-binding order.
type fakeSigner struct {
	pub  ed25519.PublicKey
	priv ed25519.PrivateKey
}

func newFakeSigner(t *testing.T) *fakeSigner {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &fakeSigner{pub: pub, priv: priv}
}

func (s *fakeSigner) PublicKey() string { return base64.StdEncoding.EncodeToString(s.pub) }

// Algorithm reports warden's own scheme; the fake stands in for the local signer.
func (s *fakeSigner) Algorithm() string { return domain.AlgorithmEd25519 }

func (s *fakeSigner) Sign(payload []byte) (string, error) {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(s.priv, payload)), nil
}

// TestRunner_ReadOnlyBatchSharesCanonical is the cost heuristic: a parallel batch
// of purely read-only steps (test, lint) needs no per-step isolation — the policy
// contract guarantees Concurrent ⇒ non-mutating — so the runner clones nothing and
// every step runs in the canonical worktree, skipping one dep materialization per
// step (the dominant cost on large JS repos).
func TestRunner_ReadOnlyBatchSharesCanonical(t *testing.T) {
	wt := &fakeWorktree{dir: "/wt", headSHA: "sha1"}
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: wt}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	// prePushCfg runs [test, lint] — both read-only, so they form one parallel batch.
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, prePushCfg())

	if _, err := r.Run(context.Background(), domain.PrePush); err != nil {
		t.Fatal(err)
	}
	if len(wt.clones) != 0 {
		t.Fatalf("read-only batch must not clone; got %d clones", len(wt.clones))
	}
}

// TestRunner_ParallelBatchIsolatesOnlyWriters guards the v0.10.1 write-race fix
// while claiming the cost win: in a batch mixing a tree-writing agent (review)
// with a read-only step (test), only the writer is isolated in its own ephemeral
// worktree (torn down after the batch); the reader shares the canonical one.
func TestRunner_ParallelBatchIsolatesOnlyWriters(t *testing.T) {
	wt := &fakeWorktree{dir: "/wt", headSHA: "sha1"}
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: wt}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	cfg := prePushCfg()
	// review is a built-in agent step (writes the tree); test is read-only. Both
	// are Concurrent, so they schedule into one parallel batch.
	cfg.Steps["pre_push"] = []domain.StepName{"review", "test"}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, cfg)

	if _, err := r.Run(context.Background(), domain.PrePush); err != nil {
		t.Fatal(err)
	}
	if len(wt.clones) != 1 {
		t.Fatalf("expected only the writer (review) to be isolated, got %d clones", len(wt.clones))
	}
	if !wt.clones[0].removed {
		t.Errorf("writer clone was not torn down after the batch")
	}
}

func TestRunner_PrePushSignsProvenance(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, prePushCfg())
	r.Signer = newFakeSigner(t)

	if _, err := r.Run(context.Background(), domain.PrePush); err != nil {
		t.Fatal(err)
	}
	if !git.note.Signed() {
		t.Fatal("expected the written provenance note to be signed")
	}
	if !git.note.VerifySignature() {
		t.Error("the runner's signature must verify (public key bound into payload)")
	}
}

func TestRunner_PrePushHappyPathPushesAndRecords(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, prePushCfg())

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != domain.OutcomePassed {
		t.Fatalf("outcome = %s, want passed", res.Outcome)
	}
	// Nothing rewrote the branch (worktree head == seed tip) and no force is
	// needed, so the push git already has queued IS warden's push: warden stands
	// aside and lets git report it honestly (#89).
	if !res.GitCompletesPush {
		t.Error("an unrewritten fast-forward should be left to git")
	}
	if git.pushed {
		t.Error("warden must not push behind git's back when git can do it")
	}
	// The gate must also anchor: a note whose commit gets collected once the
	// branch is deleted is unrecoverable, and deleting the branch is the default
	// merge flow (#212 §3).
	if len(git.anchored) != 1 || git.anchored[0] != git.head {
		t.Errorf("gate should anchor the attested commit %q, anchored %v", git.head, git.anchored)
	}
	if !git.wroteNote || !git.notesPushed {
		t.Error("expected provenance note written and pushed")
	}
	if res.Record == nil || res.Record.EvidenceChainRoot != "root" {
		t.Error("expected a run record with the evidence chain root")
	}
	if !git.wt.removed {
		t.Error("worktree must be torn down")
	}
}

func TestRunner_FailingStepBlocksPush(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{domain.StepLint: domain.StepFail}}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, prePushCfg())

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != domain.OutcomeFailed {
		t.Fatalf("outcome = %s, want failed", res.Outcome)
	}
	if git.pushed {
		t.Error("a failing step must block the push")
	}
	if kernel.approved {
		t.Error("push gate must not be reached when a step fails")
	}
}

func TestRunner_BranchMovedAborts(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", ffErr: ErrBranchMoved, wt: &fakeWorktree{dir: "/wt", headSHA: "sha2"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, approvalCfg())

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != domain.OutcomeAborted {
		t.Fatalf("outcome = %s, want aborted", res.Outcome)
	}
	if git.pushed {
		t.Error("push must not happen when the branch moved")
	}
}

func TestRunner_ErrorPaths(t *testing.T) {
	base := func() (*fakeGit, *fakeKernel) {
		return &fakeGit{root: t.TempDir(), branch: "main", head: "sha1",
				wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}},
			&fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	}

	t.Run("config load error", func(t *testing.T) {
		g, k := base()
		r := newRunner(t, g, k, fakeApprover{}, prePushCfg())
		r.Configs = fakeConfigs{err: context.Canceled}
		if _, err := r.Run(context.Background(), domain.PrePush); err == nil {
			t.Error("expected config load error to propagate")
		}
	})

	t.Run("current branch error", func(t *testing.T) {
		g, k := base()
		g.branchErr = context.Canceled
		r := newRunner(t, g, k, fakeApprover{}, prePushCfg())
		if _, err := r.Run(context.Background(), domain.PrePush); err == nil {
			t.Error("expected branch error to propagate")
		}
	})

	t.Run("unsupported hook", func(t *testing.T) {
		g, k := base()
		r := newRunner(t, g, k, fakeApprover{}, prePushCfg())
		if _, err := r.Run(context.Background(), domain.Hook("commit-msg")); err == nil {
			t.Error("expected unsupported hook error")
		}
	})

	t.Run("kernel execute error", func(t *testing.T) {
		g, k := base()
		k.execErr = context.Canceled
		r := newRunner(t, g, k, fakeApprover{}, prePushCfg())
		if _, err := r.Run(context.Background(), domain.PrePush); err == nil {
			t.Error("expected kernel execute error to propagate")
		}
	})

	t.Run("no resolvable base at all falls back to the empty tree", func(t *testing.T) {
		// A repo whose first branch is also its first push: nothing to compare
		// against, so the honest base is the empty tree, which makes the range
		// mean "everything on HEAD". It must not fail the run.
		g, k := base()
		g.mergeBaseErr = context.Canceled
		g.defaultBranchErr = context.Canceled
		r := newRunner(t, g, k, fakeApprover{approve: true}, prePushCfg())
		res, err := r.Run(context.Background(), domain.PrePush)
		if err != nil {
			t.Fatalf("an unresolvable base should be tolerated, got %v", err)
		}
		if res.Outcome != domain.OutcomePassed {
			t.Errorf("outcome = %s, want passed", res.Outcome)
		}
		for _, b := range g.diffBases {
			if b == "" {
				t.Fatal("DiffStats called with an empty base: that measures the index, not a range")
			}
		}
	})

	t.Run("a first push diffs against the integration point, not the index", func(t *testing.T) {
		// THE REGRESSION. With no upstream, diffForRisk used to pass "" to
		// DiffStats, which selected `git diff --cached` — the staged index,
		// empty at pre-push because everything is already committed. The run
		// then saw FilesTouched: 0 and Paths: nil, so no path rule could match
		// and risk read low at any size. In a PR workflow a branch is usually
		// pushed once, so the first push is the only push.
		g, k := base()
		g.branch = "feature/x"
		// The branch's own remote ref does not exist yet; origin/main does.
		g.mergeBaseErrFor = map[string]error{"origin/feature/x": context.Canceled}
		g.defaultBranchRef = "origin/main"

		r := newRunner(t, g, k, fakeApprover{approve: true}, prePushCfg())
		if _, err := r.Run(context.Background(), domain.PrePush); err != nil {
			t.Fatalf("run: %v", err)
		}

		if len(g.diffBases) != 1 || g.diffBases[0] == "" {
			t.Fatalf("DiffStats bases = %q, want exactly one non-empty base", g.diffBases)
		}
		// Having failed on its own ref, it must have asked about the
		// integration point rather than giving up.
		var askedIntegration bool
		for _, ref := range g.mergeBaseRefs {
			if ref == "origin/main" {
				askedIntegration = true
			}
		}
		if !askedIntegration {
			t.Errorf("merge-base refs = %q, want origin/main among them", g.mergeBaseRefs)
		}
	})

	t.Run("a configured PR base wins over the remote default head", func(t *testing.T) {
		// When the repo says where PRs from here go, that is the integration
		// point — it is more specific than origin/HEAD, and rebase.go already
		// orders the same two the same way.
		g, k := base()
		g.branch = "feature/y"
		g.mergeBaseErrFor = map[string]error{"origin/feature/y": context.Canceled}
		g.defaultBranchRef = "origin/main"

		cfg := prePushCfg()
		cfg.PR.Base = "develop"
		r := newRunner(t, g, k, fakeApprover{approve: true}, cfg)
		if _, err := r.Run(context.Background(), domain.PrePush); err != nil {
			t.Fatalf("run: %v", err)
		}

		for _, ref := range g.mergeBaseRefs {
			if ref == "origin/main" {
				t.Errorf("asked origin/main though pr.base is develop: %q", g.mergeBaseRefs)
			}
		}
		var askedPRBase bool
		for _, ref := range g.mergeBaseRefs {
			if ref == "origin/develop" {
				askedPRBase = true
			}
		}
		if !askedPRBase {
			t.Errorf("merge-base refs = %q, want origin/develop among them", g.mergeBaseRefs)
		}
	})
}

func TestRunner_DefaultNowAndID(t *testing.T) {
	// With Now/NewID unset the runner falls back to wall clock + timestamp id.
	g := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	k := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	r := &Runner{
		Git: g, Configs: fakeConfigs{cfg: prePushCfg()}, Kernels: &fakeFactory{kernel: k},
		Approver: fakeApprover{approve: true}, Settings: Settings{Version: "t", Remote: "origin"},
	}
	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if res.Record == nil || res.Record.RunID == "" || res.Record.Timestamp == "" {
		t.Error("default NewID/Now must produce a non-empty run id and timestamp")
	}
}

func TestRunner_OpensPRWhenEnabled(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	forge := &fakeForge{available: true, pr: domain.PRInfo{URL: "https://forge/pr/1", Created: true}}

	cfg := prePushCfg()
	cfg.PR = domain.PRConfig{Enabled: true, Base: "main"}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, cfg)
	r.Forge = forge

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != domain.OutcomePassed {
		t.Fatalf("outcome = %s, want passed", res.Outcome)
	}
	if !forge.called {
		t.Error("expected EnsurePR to be called on a passing push")
	}
	if res.PR == nil || res.PR.URL != "https://forge/pr/1" {
		t.Errorf("PR not surfaced: %+v", res.PR)
	}
	if !strings.Contains(res.Message, "https://forge/pr/1") {
		t.Errorf("message should mention the PR: %q", res.Message)
	}
	// A gate-result comment is posted by default when PRs are enabled.
	if forge.commentCount != 1 {
		t.Errorf("expected one PR comment, got %d", forge.commentCount)
	}
	if !strings.Contains(forge.commentBody, commentMarker) || !strings.Contains(forge.commentBody, "Warden gate passed") {
		t.Errorf("comment body missing marker/heading:\n%s", forge.commentBody)
	}
}

func TestRunner_SkipsPRCommentWhenDisabled(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	forge := &fakeForge{available: true, pr: domain.PRInfo{URL: "https://forge/pr/2"}}

	cfg := prePushCfg()
	cfg.PR = domain.PRConfig{Enabled: true, Comment: boolPtr(false)}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, cfg)
	r.Forge = forge

	if _, err := r.Run(context.Background(), domain.PrePush); err != nil {
		t.Fatal(err)
	}
	if !forge.called {
		t.Error("PR should still be ensured")
	}
	if forge.commentCount != 0 {
		t.Errorf("comment disabled but posted %d times", forge.commentCount)
	}
}

func TestRunner_NoPRWhenDisabledOrUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name      string
		enabled   bool
		available bool
	}{
		{"disabled", false, true},
		{"unavailable", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
			kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
			forge := &fakeForge{available: tc.available}
			cfg := prePushCfg()
			cfg.PR = domain.PRConfig{Enabled: tc.enabled}
			r := newRunner(t, git, kernel, fakeApprover{approve: true}, cfg)
			r.Forge = forge

			res, err := r.Run(context.Background(), domain.PrePush)
			if err != nil {
				t.Fatal(err)
			}
			if forge.called {
				t.Error("EnsurePR must not be called")
			}
			if res.PR != nil {
				t.Errorf("no PR expected, got %+v", res.PR)
			}
		})
	}
}

func preCommitCfg() domain.Config {
	return domain.Config{
		Hooks: domain.HookConfig{PreCommit: true},
		Steps: map[string][]domain.StepName{"pre_commit": {"lint"}},
	}
}

// preCommitAutoFixCfg grants the lint step an auto-fix budget, authorizing it to
// mutate the worktree and have those edits written back to the live tree.
func preCommitAutoFixCfg() domain.Config {
	cfg := preCommitCfg()
	cfg.Rules = []domain.Rule{{
		Match: domain.Match{},
		Then:  domain.Then{AutoFix: map[domain.StepName]int{"lint": 1}},
	}}
	return cfg
}

func TestRunner_PreCommitPassCapturesFixPatch(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1",
		wt: &fakeWorktree{dir: "/wt", headSHA: "sha1", diffSince: "PATCH"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	// A run with an auto-fix-budgeted step is authorized to write back, so its
	// worktree diff is captured and re-applied.
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, preCommitAutoFixCfg())

	res, err := r.Run(context.Background(), domain.PreCommit)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != domain.OutcomePassed {
		t.Fatalf("outcome = %s, want passed", res.Outcome)
	}
	if res.FixPatch != "PATCH" {
		t.Errorf("fix patch = %q, want PATCH", res.FixPatch)
	}
	if git.pushed {
		t.Error("pre-commit must never push")
	}
	if !git.wt.removed {
		t.Error("worktree must be torn down")
	}
}

// TestRunner_PreCommitNoAutoFixWritesNothing is the enforcement guarantee: a
// passing pre-commit whose policy granted NO auto-fix budget must return an
// empty fix patch even when a step "wrote" files in the worktree (diffSince is
// non-empty). A read-only run must never write back to the developer's tree.
func TestRunner_PreCommitNoAutoFixWritesNothing(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1",
		wt: &fakeWorktree{dir: "/wt", headSHA: "sha1", diffSince: "STRAY-WRITE"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, preCommitCfg())

	res, err := r.Run(context.Background(), domain.PreCommit)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != domain.OutcomePassed {
		t.Fatalf("outcome = %s, want passed", res.Outcome)
	}
	if res.FixPatch != "" {
		t.Errorf("fix patch = %q, want empty: a read-only run must never write back", res.FixPatch)
	}
	if git.pushed {
		t.Error("pre-commit must never push")
	}
}

func TestRunner_PreCommitFailReportsNoPatch(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1",
		wt: &fakeWorktree{dir: "/wt", headSHA: "sha1", diffSince: "PATCH"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{domain.StepLint: domain.StepFail}}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, preCommitCfg())

	res, err := r.Run(context.Background(), domain.PreCommit)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != domain.OutcomeFailed {
		t.Fatalf("outcome = %s, want failed", res.Outcome)
	}
	if res.FixPatch != "" {
		t.Error("a failed pre-commit must not offer a fix patch")
	}
}

func TestRunner_RejectedGateDoesNotPush(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	r := newRunner(t, git, kernel, fakeApprover{approve: false}, approvalCfg())

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != domain.OutcomeRejected {
		t.Fatalf("outcome = %s, want rejected", res.Outcome)
	}
	if git.pushed {
		t.Error("a declined gate must not push")
	}
}

// TestRunner_CancelledContextAbortsWithoutPushing proves a run whose context is
// already cancelled (Ctrl-C / SIGTERM at the CLI boundary) aborts at the push
// gate instead of falling through to auto-approval and pushing. prePushCfg does
// NOT require approval, so without the guard the gate would silently auto-approve
// and push even though the developer interrupted the run.
func TestRunner_CancelledContextAbortsWithoutPushing(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, prePushCfg())

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	res, err := r.Run(ctx, domain.PrePush)
	if err != nil {
		t.Fatalf("a cancelled run should abort cleanly, not error: %v", err)
	}
	if res.Outcome != domain.OutcomeAborted {
		t.Fatalf("outcome = %s, want aborted", res.Outcome)
	}
	if git.pushed {
		t.Error("a cancelled run must not push")
	}
	if kernel.approved {
		t.Error("a cancelled run must not reach the approve/push step")
	}
	if !git.wt.removed {
		t.Error("worktree must be torn down even on a cancelled run")
	}
}

// TestRunner_BatchStepErrorStillRemovesWorktree proves that when a parallel
// batch step fails operationally — the shape a recovered panic takes, since
// ExecuteBatch converts a worker panic into a per-step error — the run surfaces
// the error, does not push, and still tears down its worktree via the deferred
// cleanup (the leak the panic guard prevents).
func TestRunner_BatchStepErrorStillRemovesWorktree(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel := &fakeKernel{
		outcomes: map[domain.StepName]domain.StepStatus{},
		execErr:  errors.New("step lint panicked: boom"),
	}
	cfg := prePushCfg() // steps: test, lint
	par := true
	cfg.Parallel = &par // run them as one parallel batch through ExecuteBatch
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, cfg)

	if _, err := r.Run(context.Background(), domain.PrePush); err == nil {
		t.Fatal("a batch step error must propagate as a run error")
	}
	if git.pushed {
		t.Error("a batch step error must block the push")
	}
	if !git.wt.removed {
		t.Error("worktree must be torn down even when a batch step errors")
	}
}

// fakeSBOM returns a scripted manifest and, when revs is set, records the
// commit it was asked to read.
type fakeSBOM struct {
	manifests []domain.DependencyManifest
	revs      *[]string
}

func (f fakeSBOM) Collect(_, rev string) []domain.DependencyManifest {
	if f.revs != nil {
		*f.revs = append(*f.revs, rev)
	}
	return f.manifests
}

// The SBOM must describe the commit the note attests. A step can rewrite the
// tree, so the worktree's HEAD at seed time and the attested commit can differ;
// the collector must be handed the SHA the note is keyed by.
func TestRunner_PrePushSBOMReadsTheAttestedCommit(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha2"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, prePushCfg())
	var revs []string
	r.SBOM = fakeSBOM{revs: &revs, manifests: []domain.DependencyManifest{{Ecosystem: "go", Path: "go.sum", Digest: "sha256:abc"}}}

	if _, err := r.Run(context.Background(), domain.PrePush); err != nil {
		t.Fatal(err)
	}
	if git.note.CommitSHA == "" {
		t.Fatal("no note was written")
	}
	if len(revs) != 1 || revs[0] != git.note.CommitSHA {
		t.Fatalf("SBOM read %q, want exactly the attested commit %q", revs, git.note.CommitSHA)
	}
}

func TestRunner_PrePushAttachesSignedSBOM(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, prePushCfg())
	r.Signer = newFakeSigner(t)
	r.SBOM = fakeSBOM{manifests: []domain.DependencyManifest{{Ecosystem: "go", Path: "go.sum", Digest: "sha256:abc"}}}

	if _, err := r.Run(context.Background(), domain.PrePush); err != nil {
		t.Fatal(err)
	}
	if len(git.note.Dependencies) != 1 || git.note.Dependencies[0].Path != "go.sum" {
		t.Fatalf("expected the SBOM in the note, got %+v", git.note.Dependencies)
	}
	// The SBOM is part of the record, so it is covered by the signature.
	if !git.note.VerifySignature() {
		t.Error("signature must cover the attached SBOM")
	}
}

// TestRunner_ParallelBatchFirstStepFails guards the bug where, in a parallel
// batch, a non-last failing step terminated the run and the record loop then
// tried to fold the remaining outcome into the already-terminal run, surfacing
// the opaque "record step X: run is already terminal" instead of a clean
// Failed outcome naming the real culprit.
func TestRunner_ParallelBatchFirstStepFails(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{domain.StepTest: domain.StepFail}}
	cfg := prePushCfg() // steps: test, lint — parallel by default
	par := true
	cfg.Parallel = &par
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, cfg)

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatalf("first-step failure in a parallel batch must not error out: %v", err)
	}
	if res.Outcome != domain.OutcomeFailed {
		t.Fatalf("outcome = %s, want failed", res.Outcome)
	}
	if git.pushed {
		t.Error("a failing step must block the push")
	}
}

// Warden owns the push, so git's --force flag never reaches it. The force
// decision therefore has to come from detected ancestry plus policy — and must
// stay off for an ordinary push, so a normal run carries no extra power.
func TestRunner_PushForce(t *testing.T) {
	t.Run("a fast-forward never forces, whatever the policy says", func(t *testing.T) {
		r := &Runner{Git: &fakeGit{rewritesHistory: false}, Settings: Settings{Remote: "origin"}}
		for _, cfg := range []domain.Config{
			{},
			{Push: &domain.PushConfig{Force: domain.ForceLease}},
			{Push: &domain.PushConfig{Force: domain.ForceNever}},
		} {
			got, _, err := r.pushForce(cfg, "feature")
			if err != nil {
				t.Fatalf("cfg %+v: %v", cfg.Push, err)
			}
			if got != domain.ForceNever {
				t.Errorf("cfg %+v: force = %q, want %q for a fast-forward", cfg.Push, got, domain.ForceNever)
			}
		}
	})

	t.Run("a rewrite uses the lease by default", func(t *testing.T) {
		r := &Runner{Git: &fakeGit{rewritesHistory: true}, Settings: Settings{Remote: "origin"}}
		got, _, err := r.pushForce(domain.Config{}, "feature")
		if err != nil {
			t.Fatal(err)
		}
		if got != domain.ForceLease {
			t.Errorf("force = %q, want %q", got, domain.ForceLease)
		}
	})

	t.Run("push.force never refuses, naming the knob", func(t *testing.T) {
		r := &Runner{Git: &fakeGit{rewritesHistory: true}, Settings: Settings{Remote: "origin"}}
		_, _, err := r.pushForce(domain.Config{Push: &domain.PushConfig{Force: domain.ForceNever}}, "feature")
		if !errors.Is(err, ErrPushRewritesHistory) {
			t.Fatalf("err = %v, want ErrPushRewritesHistory", err)
		}
		if !strings.Contains(err.Error(), "push.force") {
			t.Errorf("the message must name the knob that unblocks it: %q", err)
		}
	})

	t.Run("unreadable ancestry never forces on a guess", func(t *testing.T) {
		r := &Runner{
			Git:      &fakeGit{rewritesHistory: true, rewritesErr: errors.New("no such ref")},
			Settings: Settings{Remote: "origin"},
		}
		got, _, err := r.pushForce(domain.Config{}, "feature")
		if err != nil {
			t.Fatal(err)
		}
		if got != domain.ForceNever {
			t.Errorf("force = %q, want %q — an error is not a license to rewrite", got, domain.ForceNever)
		}
	})
}

// Standing aside is only safe when git's queued push is byte-for-byte warden's.
// Git pushes the ref value it captured BEFORE the hook ran, so any rewrite —
// and any push needing a force — must still go through warden.
func TestRunner_DelegatesToGitOnlyWhenSafe(t *testing.T) {
	r := &Runner{}
	cases := []struct {
		name     string
		final    string
		seed     string
		force    domain.PushForce
		pr       bool
		delegate bool
	}{
		{"unrewritten fast-forward", "sha1", "sha1", domain.ForceNever, false, true},
		// An auto-fix or amending agent step moved the branch; git would publish
		// the UNVALIDATED pre-fix commit it captured before the hook.
		{"a step rewrote the branch", "sha2", "sha1", domain.ForceNever, false, false},
		// Git's own push is not forced, so a rebased branch would be rejected —
		// and the alternative developers reach for is a gate bypass (#85).
		{"push needs a lease", "sha1", "sha1", domain.ForceLease, false, false},
		{"rewritten and needs a lease", "sha2", "sha1", domain.ForceLease, false, false},
		// Git does not push until the hook exits, so a delegating run calls the
		// forge while the branch is still absent from the remote.
		{"a PR is to be opened", "sha1", "sha1", domain.ForceNever, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := r.delegateToGit(tc.final, tc.seed, tc.force, tc.pr); got != tc.delegate {
				t.Errorf("delegateToGit(%q, %q, %q, pr=%v) = %v, want %v", tc.final, tc.seed, tc.force, tc.pr, got, tc.delegate)
			}
		})
	}
}

// TestRunner_PRRunPushesBeforeOpeningIt is the regression guard for the silent
// half of the bug: PR creation is best-effort, so delegating did not fail — it
// just produced no PR, on exactly the first push where you need one.
func TestRunner_PRRunPushesBeforeOpeningIt(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "feature", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	cfg := prePushCfg()
	cfg.PR = domain.PRConfig{Enabled: true}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, cfg)
	forge := &fakeForge{available: true, pr: domain.PRInfo{URL: "https://example.test/pr/1"}}
	r.Forge = forge

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if res.GitCompletesPush {
		t.Error("a run that opens a PR must not delegate: the branch would not be on the remote yet")
	}
	if !git.pushed {
		t.Fatal("warden must push before calling the forge")
	}
	if !forge.called {
		t.Error("expected the PR to be opened")
	}
	if res.PR == nil {
		t.Error("expected the opened PR on the result")
	}
}

// TestPushedMessage_NamesWhatLandedWhere covers the reporting half of #89.
func TestPushedMessage_NamesWhatLandedWhere(t *testing.T) {
	got := pushedMessage("0123456789abcdef0123", "", "origin", "feature", false, false)
	if !strings.Contains(got, "pushed 0123456789ab to origin/feature") {
		t.Errorf("pushedMessage = %q, want it to name the sha and target", got)
	}
	// A delegating run must not claim a push git has not performed yet.
	if got := pushedMessage("0123456789abcdef0123", "", "origin", "feature", true, false); strings.Contains(got, "pushed 0123") {
		t.Errorf("delegating run claimed a push it did not perform: %q", got)
	}
	// An unreadable HEAD must not render a blank sha into the success line.
	if got := pushedMessage("", "", "origin", "feature", false, false); strings.Contains(got, "pushed  to") {
		t.Errorf("empty sha leaked into the message: %q", got)
	}
	// Nor must an --attest-only run, which pushes nothing by design. In
	// production it printed "pushed ec0667e2aec1 to origin/main" — about a commit
	// the FORGE created and warden never touched, in the one mode built for
	// exactly that case.
	got = pushedMessage("0123456789abcdef0123", "", "origin", "main", false, true)
	if strings.Contains(got, "pushed 0123") {
		t.Errorf("attest-only run claimed a push it did not perform: %q", got)
	}
	if !strings.Contains(got, "attested 0123456789ab") {
		t.Errorf("attest-only run must name what it DID: %q", got)
	}
}

// When a step rewrites the branch, warden pushes the validated commit itself —
// the case that must keep working, since git would otherwise publish the
// pre-fix commit.
func TestRunner_PushesItselfWhenAStepRewroteTheBranch(t *testing.T) {
	git := &fakeGit{
		root: t.TempDir(), branch: "main", head: "sha1",
		wt: &fakeWorktree{dir: "/wt", headSHA: "sha2"}, // a step amended
	}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, prePushCfg())

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != domain.OutcomePassed {
		t.Fatalf("outcome = %s, want passed", res.Outcome)
	}
	if !git.pushed {
		t.Error("warden must push the validated commit when git would publish the pre-fix one")
	}
	if res.GitCompletesPush {
		t.Error("git cannot be trusted to complete a push whose ref warden moved")
	}
}

// TestRunner_RefusesToForceOverSomeoneElsesWork is the guard for the data-loss
// path: push.force:lease let warden delete a colleague's commit from a shared
// branch, silently, because --force-with-lease is satisfied once you have
// fetched it. Reproduced against a real remote before this fix.
func TestRunner_RefusesToForceOverSomeoneElsesWork(t *testing.T) {
	// The override must not leak in from the environment. warden runs `test` as
	// a pre-push step in its own repo, so a developer legitimately pushing with
	// WARDEN_ALLOW_DISCARD=1 — the exact case the override exists for — would
	// otherwise fail this test during that very push, and the override would be
	// self-defeating. Found doing precisely that (#138).
	t.Setenv("WARDEN_ALLOW_DISCARD", "")

	git := &fakeGit{
		root: t.TempDir(), branch: "shared", head: "sha1",
		wt:              &fakeWorktree{dir: "/wt", headSHA: "sha1"},
		rewritesHistory: true, // the remote tip is not an ancestor of ours
		unmergedRemote:  []string{"47393a2 COLLEAGUE WORK"},
	}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	cfg := prePushCfg()
	cfg.Push = &domain.PushConfig{Force: "lease"}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, cfg)

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome == domain.OutcomePassed {
		t.Fatal("a push that would delete a colleague's commit must not pass")
	}
	// The message is what the developer actually reads, so it must name the
	// commit at risk rather than say "push failed".
	if !strings.Contains(res.Message, "COLLEAGUE WORK") {
		t.Errorf("the refusal must name what would be lost: %s", res.Message)
	}
	if !strings.Contains(res.Message, "git pull --rebase") {
		t.Errorf("the refusal must say how to proceed: %s", res.Message)
	}
	if git.pushed {
		t.Error("warden must not push when the force would discard remote-only work")
	}

	// And the error identity is available to callers that check it.
	rr := &Runner{Git: git, Settings: Settings{Remote: "origin"}}
	if _, _, err := rr.pushForce(cfg, "shared"); !errors.Is(err, ErrPushDiscardsRemoteWork) {
		t.Errorf("pushForce err = %v, want ErrPushDiscardsRemoteWork", err)
	}
}

// A rebased branch with nothing remote-only still publishes: that is the whole
// point of push.force: lease (#85), and this guard must not undo it.
func TestRunner_LeaseStillPublishesAPureRewrite(t *testing.T) {
	git := &fakeGit{
		root: t.TempDir(), branch: "feature", head: "sha1",
		wt:              &fakeWorktree{dir: "/wt", headSHA: "sha1"},
		rewritesHistory: true,
		unmergedRemote:  nil, // the remote holds only our own pre-rewrite commits
	}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	cfg := prePushCfg()
	cfg.Push = &domain.PushConfig{Force: "lease"}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, cfg)

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != domain.OutcomePassed {
		t.Fatalf("outcome = %s, want passed", res.Outcome)
	}
	if !git.pushed || git.pushForce != domain.ForceLease {
		t.Errorf("expected a leased force push, got pushed=%v force=%q", git.pushed, git.pushForce)
	}
}

// An unreadable comparison must not be treated as "nothing to lose".
func TestRunner_RefusesToForceWhenItCannotTell(t *testing.T) {
	git := &fakeGit{
		root: t.TempDir(), branch: "shared", head: "sha1",
		wt:                &fakeWorktree{dir: "/wt", headSHA: "sha1"},
		rewritesHistory:   true,
		unmergedRemoteErr: errors.New("git cherry exploded"),
	}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	cfg := prePushCfg()
	cfg.Push = &domain.PushConfig{Force: "lease"}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, cfg)

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome == domain.OutcomePassed {
		t.Fatal("an unreadable comparison must not be treated as nothing-to-lose")
	}
	if git.pushed {
		t.Error("must not force on a guess")
	}
	rr := &Runner{Git: git, Settings: Settings{Remote: "origin"}}
	if _, _, err := rr.pushForce(cfg, "shared"); !errors.Is(err, ErrPushDiscardsRemoteWork) {
		t.Errorf("pushForce err = %v, want ErrPushDiscardsRemoteWork", err)
	}
}

// TestRunner_AllowDiscardIsScopedToThisGuard covers the override added for #124:
// the guard's only escape used to be `git push --no-verify`, which skips test,
// lint AND security-scan. An override that disproportionate teaches people to
// reach for it routinely, so the scan stops running precisely on the branches
// that just absorbed someone else's changes.
func TestRunner_AllowDiscardIsScopedToThisGuard(t *testing.T) {
	// Clear it explicitly: this test asserts the guard's behavior with the
	// override ABSENT, and the developer most likely to run the suite with it
	// set in the environment is the one using it for a real push. See
	// TestRunner_RefusesToForceOverSomeoneElsesWork for why that is not
	// hypothetical.
	t.Setenv("WARDEN_ALLOW_DISCARD", "")

	git := &fakeGit{rewritesHistory: true, unmergedRemote: []string{"abc1234 COLLEAGUE WORK"}}
	cfg := prePushCfg()
	rr := &Runner{Git: git, Settings: Settings{Remote: "origin"}}

	// Without the override the guard holds.
	if _, _, err := rr.pushForce(cfg, "shared"); !errors.Is(err, ErrPushDiscardsRemoteWork) {
		t.Fatalf("without the override the guard must hold, got %v", err)
	}

	t.Setenv("WARDEN_ALLOW_DISCARD", "1")
	force, warn, err := rr.pushForce(cfg, "shared")
	if err != nil {
		t.Fatalf("with the override the push must proceed, got %v", err)
	}
	if force == domain.ForceNever {
		t.Error("the override must still force; it exists to allow this push")
	}
	// Loud, not silent: the commits being dropped have to be named, or the
	// override becomes the same silent discard the guard exists to prevent.
	if !strings.Contains(warn, "COLLEAGUE WORK") {
		t.Errorf("the override must name what it dropped, got %q", warn)
	}
	if !strings.Contains(warn, "WARDEN_ALLOW_DISCARD") {
		t.Errorf("the warning must say why it proceeded, got %q", warn)
	}
}

// TestRunner_AllowDiscardDoesNotOverrideForceNever keeps the override scoped:
// push.force: never is a repo POLICY decision, not a per-push safety check, and
// an env var must not be able to overrule it.
func TestRunner_AllowDiscardDoesNotOverrideForceNever(t *testing.T) {
	t.Setenv("WARDEN_ALLOW_DISCARD", "1")
	git := &fakeGit{rewritesHistory: true, unmergedRemote: []string{"abc1234 COLLEAGUE WORK"}}
	rr := &Runner{Git: git, Settings: Settings{Remote: "origin"}}
	cfg := domain.Config{Push: &domain.PushConfig{Force: domain.ForceNever}}
	if _, _, err := rr.pushForce(cfg, "shared"); !errors.Is(err, ErrPushRewritesHistory) {
		t.Errorf("push.force: never must still refuse, got %v", err)
	}
}

// TestRunner_AllowDiscardRejectsFalseyValues stops `WARDEN_ALLOW_DISCARD=0`
// from reading as consent — an exported-but-unset variable is a plausible
// accident, and this guard should fail closed.
func TestRunner_AllowDiscardRejectsFalseyValues(t *testing.T) {
	for _, v := range []string{"", "0", "false", "FALSE", "  "} {
		t.Setenv("WARDEN_ALLOW_DISCARD", v)
		git := &fakeGit{rewritesHistory: true, unmergedRemote: []string{"abc1234 COLLEAGUE WORK"}}
		rr := &Runner{Git: git, Settings: Settings{Remote: "origin"}}
		if _, _, err := rr.pushForce(prePushCfg(), "shared"); !errors.Is(err, ErrPushDiscardsRemoteWork) {
			t.Errorf("WARDEN_ALLOW_DISCARD=%q must not grant consent, got %v", v, err)
		}
	}
}

// fakeDepDrift returns scripted drift and, when revs is set, records the
// commit it was asked to read.
type fakeDepDrift struct {
	drifts []domain.DepDrift
	revs   *[]string
}

func (f fakeDepDrift) DetectDepDrift(_, rev string) []domain.DepDrift {
	if f.revs != nil {
		*f.revs = append(*f.revs, rev)
	}
	return f.drifts
}

// Drift has to reach the signed record, not just a terminal.
//
// RunRecord.Dependencies digests the lockfiles the COMMIT carries. Warden
// exposes node_modules from the live checkout rather than reinstalling, so
// those digests are not a claim that the run resolved against them — a caveat
// that lived only in a source comment. A verifier reading the note months
// later saw digested lockfiles and nothing else.
//
// A warning would not fix that: the terminal output is ephemeral and the note
// is the durable artifact warden exists to produce. Putting drift inside the
// record puts it inside the evidence chain and the signature (#204).
func TestRunner_PrePushRecordsDependencyDrift(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, prePushCfg())
	r.Signer = newFakeSigner(t)
	r.SBOM = fakeSBOM{manifests: []domain.DependencyManifest{{Ecosystem: "npm", Path: "package-lock.json", Digest: "sha256:abc"}}}
	r.DepDrift = fakeDepDrift{drifts: []domain.DepDrift{{
		Lockfile:   "package-lock.json",
		Mismatched: []string{"node_modules/left-pad: 1.2.0 != 1.3.0"},
	}}}

	if _, err := r.Run(context.Background(), domain.PrePush); err != nil {
		t.Fatal(err)
	}

	if len(git.note.DependenciesDrifted) != 1 {
		t.Fatalf("drift did not reach the note: %+v", git.note.DependenciesDrifted)
	}
	if got := git.note.DependenciesDrifted[0].Lockfile; got != "package-lock.json" {
		t.Errorf("drift lockfile = %q, want package-lock.json", got)
	}
	// The whole point: a caveat the verifier cannot trust is not a caveat.
	if !git.note.VerifySignature() {
		t.Error("signature must cover the recorded drift")
	}
	// The SBOM still says what it always said; drift qualifies it, not replaces it.
	if len(git.note.Dependencies) != 1 {
		t.Errorf("recording drift must not drop the SBOM: %+v", git.note.Dependencies)
	}
}

// Drift is a signed statement about the commit the note attests, read from
// that commit's lockfiles, so the detector must be handed exactly that SHA —
// and, when HEAD cannot be read, not consulted at all: no commit, no claim.
func TestRunner_PrePushDepDriftReadsTheAttestedCommit(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha2"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, prePushCfg())
	var revs []string
	r.DepDrift = fakeDepDrift{revs: &revs}

	if _, err := r.Run(context.Background(), domain.PrePush); err != nil {
		t.Fatal(err)
	}
	if git.note.CommitSHA == "" {
		t.Fatal("no note was written")
	}
	if len(revs) != 1 || revs[0] != git.note.CommitSHA {
		t.Fatalf("drift read %q, want exactly the attested commit %q", revs, git.note.CommitSHA)
	}
}

func TestRunner_PrePushDepDriftSkippedWithoutACommit(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", headFailAfter: 1, wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, prePushCfg())
	var revs []string
	r.DepDrift = fakeDepDrift{revs: &revs, drifts: []domain.DepDrift{{Lockfile: "package-lock.json", Missing: []string{"node_modules/a"}}}}

	_, _ = r.Run(context.Background(), domain.PrePush)
	if len(revs) != 0 {
		t.Fatalf("drift detector consulted with no attested commit: %q", revs)
	}
	if len(git.note.DependenciesDrifted) != 0 {
		t.Errorf("drift recorded with no attested commit: %+v", git.note.DependenciesDrifted)
	}
}

// No drift must leave the field absent, so a clean run's note carries no
// empty array implying the check ran and found something to say.
func TestRunner_NoDriftLeavesTheRecordSilent(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, prePushCfg())
	r.Signer = newFakeSigner(t)
	r.DepDrift = fakeDepDrift{drifts: nil}

	if _, err := r.Run(context.Background(), domain.PrePush); err != nil {
		t.Fatal(err)
	}
	if len(git.note.DependenciesDrifted) != 0 {
		t.Errorf("a clean run recorded drift: %+v", git.note.DependenciesDrifted)
	}
}

// The point of publishing a status is a repository whose CI cannot run: the
// gate ran here, so it says so on the commit branch protection is watching.
func TestRunner_PublishesTheGateStatusWhenEnabled(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	forge := &fakeForge{available: true}

	cfg := prePushCfg()
	cfg.Status = domain.StatusConfig{Enabled: boolPtr(true)}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, cfg)
	r.Forge = forge

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != domain.OutcomePassed {
		t.Fatalf("outcome = %s, want passed", res.Outcome)
	}
	if len(forge.statuses) != 1 {
		t.Fatalf("published %d statuses, want 1: %+v", len(forge.statuses), forge.statuses)
	}
	got := forge.statuses[0]
	if got.sha != "sha1" {
		t.Errorf("status attached to %q, want the pushed commit", got.sha)
	}
	if got.state != "success" {
		t.Errorf("state = %q, want success", got.state)
	}
	// The context has to be one warden alone writes: a status published under
	// the Action's job name sits beside the Action's own failing check run,
	// and the branch stays blocked.
	if got.context != domain.DefaultStatusContext {
		t.Errorf("context = %q, want %q", got.context, domain.DefaultStatusContext)
	}
	if got.description == "" {
		t.Error("published an empty description")
	}
}

// Off unless asked for: publishing writes to a surface other people read as
// CI, and no one should acquire that behavior by upgrading warden.
func TestRunner_PublishesNothingByDefault(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	forge := &fakeForge{available: true}

	r := newRunner(t, git, kernel, fakeApprover{approve: true}, prePushCfg())
	r.Forge = forge

	if _, err := r.Run(context.Background(), domain.PrePush); err != nil {
		t.Fatal(err)
	}
	if len(forge.statuses) != 0 {
		t.Errorf("published without being asked: %+v", forge.statuses)
	}
}

// The push already happened. A forge that refuses the status must not turn a
// successful gate into a failure — it becomes a warning, like the note push.
func TestRunner_AFailedStatusIsAWarningNotAFailure(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	forge := &fakeForge{available: true, statusErr: errors.New("403 from the forge")}

	cfg := prePushCfg()
	cfg.Status = domain.StatusConfig{Enabled: boolPtr(true)}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, cfg)
	r.Forge = forge

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatalf("a status failure unwound the run: %v", err)
	}
	if res.Outcome != domain.OutcomePassed {
		t.Fatalf("outcome = %s, want passed", res.Outcome)
	}
	if !slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.Contains(w, "status") }) {
		t.Errorf("no warning about the unpublished status: %q", res.Warnings)
	}
}

// A gate that did not pass has nothing to publish. Reporting success for a run
// that never pushed would be the one failure mode that matters here.
func TestRunner_PublishesNothingWhenTheGateFails(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{"test": domain.StepFail}}
	forge := &fakeForge{available: true}

	cfg := prePushCfg()
	cfg.Status = domain.StatusConfig{Enabled: boolPtr(true)}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, cfg)
	r.Forge = forge

	res, _ := r.Run(context.Background(), domain.PrePush)
	if res.Outcome == domain.OutcomePassed {
		t.Fatal("fixture did not fail the gate")
	}
	if len(forge.statuses) != 0 {
		t.Errorf("reported success for a gate that failed: %+v", forge.statuses)
	}
}

// The forge refuses a status for a commit it has never seen ("No commit found
// for SHA"), and when git is completing the push the branch has not reached it
// yet. Observed on two repositories where the status silently 422'd while the
// gate reported success.
func TestRunner_MakesTheCommitReachableBeforePublishingItsStatus(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	forge := &fakeForge{available: true}

	cfg := prePushCfg()
	cfg.Status = domain.StatusConfig{Enabled: boolPtr(true)}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, cfg)
	r.Forge = forge

	if _, err := r.Run(context.Background(), domain.PrePush); err != nil {
		t.Fatal(err)
	}

	if !slices.Contains(git.anchorsPushed, "sha1") {
		t.Errorf("published a status without first making sha1 reachable: %v", git.anchorsPushed)
	}
	if len(forge.statuses) != 1 {
		t.Fatalf("statuses = %d, want 1", len(forge.statuses))
	}
}

// If the commit cannot be made reachable, publishing would fail confusingly at
// the forge. Say why here instead, and do not call the forge at all.
func TestRunner_SkipsThePublishWhenTheCommitCannotReachTheRemote(t *testing.T) {
	git := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	git.anchorErr = errors.New("remote refused refs/warden/*")
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	forge := &fakeForge{available: true}

	cfg := prePushCfg()
	cfg.Status = domain.StatusConfig{Enabled: boolPtr(true)}
	r := newRunner(t, git, kernel, fakeApprover{approve: true}, cfg)
	r.Forge = forge

	res, err := r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatalf("an unreachable commit unwound the run: %v", err)
	}
	if res.Outcome != domain.OutcomePassed {
		t.Fatalf("outcome = %s, want passed", res.Outcome)
	}
	if len(forge.statuses) != 0 {
		t.Errorf("called the forge for a commit it cannot see: %+v", forge.statuses)
	}
	if !slices.ContainsFunc(res.Warnings, func(w string) bool {
		return strings.Contains(w, "reachable")
	}) {
		t.Errorf("no warning explaining why the status is missing: %q", res.Warnings)
	}
}

func TestRunner_ContainerBatchIsolatesDependencyInstalls(t *testing.T) {
	wt := &fakeWorktree{dir: "/wt", headSHA: "sha1"}
	policy := domain.ResolvedPolicy{Steps: []domain.StepName{domain.StepLint, domain.StepTest}, Execution: domain.ExecutionConfig{Image: "checks:dev"}}
	runner := &Runner{}
	run := domain.NewRun("container-test", domain.PrePush, policy, "main")
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	if err := runner.runBatch(context.Background(), run, kernel, policy.Steps, wt, newWorktreeRegistry(), policy, newTimingRecorder(time.Now, nil)); err != nil {
		t.Fatal(err)
	}
	if len(wt.clones) != 2 {
		t.Fatalf("parallel container checks shared dependency install tree: %d clones", len(wt.clones))
	}
	for _, clone := range wt.clones {
		if !clone.removed {
			t.Fatal("container worktree not removed")
		}
	}
}

func TestRunner_ContainerIsolationFailureCannotShareTree(t *testing.T) {
	wt := &fakeWorktree{dir: "/wt", headSHA: "sha1", cloneErr: errors.New("disk unavailable")}
	policy := domain.ResolvedPolicy{Steps: []domain.StepName{domain.StepLint, domain.StepTest}, Execution: domain.ExecutionConfig{Image: "checks:dev"}}
	runner := &Runner{}
	run := domain.NewRun("container-test", domain.PrePush, policy, "main")
	kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	if err := runner.runBatch(context.Background(), run, kernel, policy.Steps, wt, newWorktreeRegistry(), policy, newTimingRecorder(time.Now, nil)); err == nil {
		t.Fatal("failed container isolation fell back to shared tree")
	}
}

// TestPushedMessage_SaysWhenTheCommitWasReplaced pins #409's reporting half: a
// push of a commit the gate produced in place of the developer's must say so,
// naming both, instead of the old "local branch fast-forwarded".
func TestPushedMessage_SaysWhenTheCommitWasReplaced(t *testing.T) {
	got := pushedMessage("bbbbbbbbbbbbbbbb", "aaaaaaaaaaaaaaaa", "origin", "feature", false, false)
	for _, want := range []string{"pushed bbbbbbbbbbbb to origin/feature", "in place of your aaaaaaaaaaaa", "local branch moved to bbbbbbbbbbbb"} {
		if !strings.Contains(got, want) {
			t.Errorf("pushedMessage = %q, want it to contain %q", got, want)
		}
	}
	if got := pushedMessage("aaaaaaaaaaaaaaaa", "aaaaaaaaaaaaaaaa", "origin", "feature", false, false); strings.Contains(got, "moved") || strings.Contains(got, "fast-forwarded") {
		t.Errorf("an unchanged commit must not claim the local branch moved: %q", got)
	}
}

// TestRefuseUnconsentedRewrite pins #409's decision table. Git only runs the
// hook for a non-fast-forward ref when the developer forced it, so their own
// commit rewriting the remote is consent; the gate's commit rewriting it alone
// is not.
func TestRefuseUnconsentedRewrite(t *testing.T) {
	const seed, final = "5eed000000000000", "f1a1000000000000"
	cases := []struct {
		name    string
		seed    string
		at      map[string]bool
		err     error
		refused bool
	}{
		{name: "nothing rewritten by the gate", seed: final, at: map[string]bool{final: true}},
		{name: "gate result fast-forwards", seed: seed, at: map[string]bool{seed: false, final: false}},
		{name: "developer forced, gate rewrote further", seed: seed, at: map[string]bool{seed: true, final: true}},
		{name: "only the gate's result rewrites", seed: seed, at: map[string]bool{seed: false, final: true}, refused: true},
		{name: "ancestry unreadable", seed: seed, err: errors.New("bad object"), refused: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := &fakeGit{rewritesAt: tc.at, rewritesErr: tc.err}
			if tc.err != nil {
				g.rewritesAt = nil
			}
			r := &Runner{Git: g, Settings: Settings{Remote: "origin"}}
			err := r.refuseUnconsentedRewrite("feature", tc.seed, final)
			if got := errors.Is(err, ErrRewriteNotConsented); got != tc.refused {
				t.Fatalf("refused = %v (err %v), want %v", got, err, tc.refused)
			}
		})
	}
}
