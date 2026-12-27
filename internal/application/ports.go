package application

import (
	"context"
	"os"

	"go.klarlabs.de/warden/internal/domain"
)

// WorkspaceSource reads what a run's per-workspace steps are selected from,
// out of git objects only: manifests are never read from the filesystem and
// no package manager runs (design 0006 §1).
type WorkspaceSource interface {
	// TrackedTree writes the tree object of dir's tracked state — its index
	// plus unstaged edits to tracked files, untracked files excluded — and
	// returns its name. dir's own index is left untouched.
	TrackedTree(dir string) (string, error)
	// Discover reads the workspace graph of a commit or tree for the named
	// ecosystems. Manifests of other ecosystems are not read, so they can
	// neither fail discovery nor change the graph.
	Discover(rev string, ecosystems []string) (domain.WorkspaceGraph, error)
	// ChangedPaths lists the paths that differ between two commits or trees,
	// a rename reported as a delete plus an add.
	ChangedPaths(from, to string) ([]string, error)
	// ConfigurationDigestAt is the digest of the effective configuration
	// committed at rev (extends chain included), the value policy resolution
	// records as ConfigurationDigest.
	ConfigurationDigestAt(rev string) (string, error)
}

// ConfigRepository loads the domain Config for the repository under gate.
// Infrastructure adapts the on-disk .warden.yaml to it, so the application
// layer never touches the filesystem or the YAML representation directly.
type ConfigRepository interface {
	Load() (domain.Config, error)
}

// Git is the repository port the Runner drives. Infrastructure adapts the git
// CLI to it; the Runner never shells out itself. All mutation happens in a
// Worktree, never the user's live checkout (§4.2/§4.3).
type Git interface {
	CurrentBranch() (string, error)
	HeadSHA() (string, error)
	// GitDir is the repository's .git directory. It is the stable per-clone
	// location warden roots local, never-committed state at — notably the build
	// cache that lets a compiled language reuse work across runs.
	GitDir() (string, error)
	// MergeBase returns the merge-base of HEAD and ref (e.g. "origin/main"),
	// used as the diff base for risk. Empty ref falls back to HEAD's parent.
	MergeBase(ref string) (string, error)
	// DiffStats summarizes base..HEAD; StagedDiffStats summarizes the index.
	// An empty base is an ERROR, not a mode — the index is StagedDiffStats.
	// See Repo.DiffStats for what that overload cost.
	DiffStats(base string) (domain.DiffStats, error)
	StagedDiffStats() (domain.DiffStats, error)
	// MergeBaseOf and DiffStatsBetween are MergeBase and DiffStats for a
	// named commit instead of HEAD: a run that gates a merge result
	// (Settings.Commit) measures that commit, not the checkout.
	MergeBaseOf(commit, ref string) (string, error)
	DiffStatsBetween(base, commit string) (domain.DiffStats, error)
	// DefaultBranchRef is the remote's default head ("origin/main"): the
	// integration point, and the only sensible diff base for a branch that has
	// no upstream of its own yet.
	DefaultBranchRef(remote string) (string, error)
	// EmptyTree is the base that makes base..HEAD mean "everything on this
	// branch", for the repo that has no default head to compare against either.
	EmptyTree() (string, error)

	// SeedWorktreeFrom* build the disposable worktree. materializeDeps independently
	// copies gitignored dependency dirs (node_modules) into it as real files
	// rather than symlinking them, for build tools that reject an out-of-root
	// symlink (Next.js/Turbopack). See domain.Config.MaterializeDeps.
	SeedWorktreeFromHead(materializeDeps bool) (Worktree, error)
	SeedWorktreeFromBranch(branch string, materializeDeps bool) (Worktree, error)

	// FastForwardTo advances branch to sha only if branch still points at
	// expectedTip, else returns a branch-moved error (the mid-run guard).
	FastForwardTo(branch, sha, expectedTip string) error
	// Push publishes branch to remote. force selects how a branch whose history
	// no longer fast-forwards is handled — warden owns the push, so git's own
	// --force flag never reaches it (see domain.PushForce).
	Push(remote, branch string, force domain.PushForce) error
	// PushRewritesHistory reports whether pushing branch would discard commits
	// the remote has, i.e. whether a force is needed at all.
	PushRewritesHistory(remote, branch string) (bool, error)
	// RewritesRemoteAt reports whether updating remote/branch to sha would
	// discard commits the remote has, without reading or moving the branch ref.
	RewritesRemoteAt(remote, branch, sha string) (bool, error)
	// PushSpanBase is the newest commit on branch the remote already has, so
	// (base, tip] is what this push publishes — the span a run vouches for.
	PushSpanBase(remote, branch string) (string, error)
	// SpanTrailers returns the commit-message trailers of every commit in
	// (base, head], merges included, as git parsed them; an empty base reads
	// head alone. It feeds the authorship observation (ADR 0007 §4).
	SpanTrailers(base, head string) ([]domain.CommitTrailers, error)
	// UnmergedRemoteCommits lists commits on remote/branch that have NO
	// patch-equivalent in the local branch — i.e. work a force-push would
	// destroy, as opposed to our own commits the remote holds in a pre-rewrite
	// form. Each entry is a short sha and subject, for naming them in a refusal.
	UnmergedRemoteCommits(remote, branch string) ([]string, error)
	WriteNote(sha string, rec domain.RunRecord) error
	// CommitTree is the tree object of a commit.
	CommitTree(rev string) (string, error)
	// FullScopeAnchor walks the first-parent ancestors of rev, nearest
	// first and rev itself excluded, at most limit of them, and returns the
	// first commit carrying a note that accept takes (found false when none
	// does). Before walking it fetches remote's notes, best-effort and
	// fast-forward only, so a full-scope note CI wrote can anchor; a fetch
	// that fails or would discard a local note changes nothing. Notes that
	// cannot be read are skipped, never accepted.
	FullScopeAnchor(remote, rev string, limit int, accept func(AnchorCandidate) bool) (AnchorCandidate, bool, error)
	// NotedCommit reads the note on sha itself, as FullScopeAnchor reads each
	// candidate (hash-verified, with the commit's tree from git). found is
	// false when sha has no note or its note cannot be read.
	NotedCommit(sha string) (AnchorCandidate, bool, error)
	// AnchorAttested keeps an attested commit reachable so gc cannot prune the
	// object out from under its own note (#212 §3).
	AnchorAttested(sha string) error
	// PushAnchor makes ONE commit reachable on the remote under its anchor ref
	// and reports whether it worked, unlike the bulk anchor push that rides
	// along with the notes. Publishing a commit status needs this: the forge
	// refuses a status for a SHA it has never seen.
	PushAnchor(remote, sha string) error
	// PushNotes publishes the notes, and the anchors of commits only: an
	// anchor sends its commit.
	PushNotes(remote string, commits ...string) error
	// WriteLocalNote keeps a note and its commit under refs warden never
	// pushes, for a gate started by hand (ADR 0016 §1.4).
	WriteLocalNote(sha string, rec domain.RunRecord) error
	// PromoteLocalNote makes that note, unchanged, the commit's note. It
	// fails when the commit has one.
	PromoteLocalNote(sha, blob string) error
}

// AnchorCandidate is a noted commit a FullScopeAnchor walk offers: the commit,
// its tree read from git, and the record its note holds.
type AnchorCandidate struct {
	SHA    string
	Tree   string
	Record domain.RunRecord
}

// Worktree is a disposable checkout the pipeline mutates. Remove tears it down.
type Worktree interface {
	Dir() string
	// Clone makes an ephemeral worktree matching this one's current tracked state,
	// used to isolate a parallel-batch step; the caller Removes it after the step.
	// materializeDeps mirrors the run's dependency-exposure mode.
	Clone(materializeDeps bool) (Worktree, error)
	// HeadSHA is the worktree's current commit, read after steps have run and
	// (for rebase/fix steps) committed their changes.
	HeadSHA() (string, error)
	// TrackedDirty detects staged or unstaged changes relative to HEAD.
	TrackedDirty() (bool, error)
	// DiffSince returns a patch of everything changed in the worktree relative
	// to the commit it was seeded from — used to re-apply pre-commit fixes.
	DiffSince() (string, error)
	// TreeState captures HEAD, the index tree and the tracked files' unstaged
	// changes, for the guard around agent steps under a compliance profile.
	TreeState() (domain.TreeState, error)
	// ChangeSnapshot lists the paths that differ from HEAD, tracked and
	// untracked (not ignored), with each file's size, mode and modification
	// time, so the runner can tell whether steps sharing this worktree wrote
	// to it (#535).
	ChangeSnapshot() (domain.WorktreeSnapshot, error)
	Remove() error
}

// StepOutcome is the Runner-facing result of executing one action through the
// kernel: the normalized step result, whether the kernel paused for approval,
// and the session id needed to resume it.
type StepOutcome struct {
	Result        domain.StepResult
	NeedsApproval bool
	SessionID     string
}

// Kernel is a per-run execution kernel (one axi kernel behind the port). The
// Runner executes steps through it and resolves the approval pause on the
// terminal push.
type Kernel interface {
	Execute(ctx context.Context, step domain.StepName) (StepOutcome, error)
	// ExecuteBatch runs steps concurrently and returns their outcomes in steps
	// order. onFinish, when non-nil, is called (concurrency-safe) as each step
	// completes so a live UI can show staggered progress. Evidence is folded into
	// the run's chain in steps order after all finish, so provenance stays
	// deterministic regardless of completion order.
	ExecuteBatch(ctx context.Context, steps []domain.StepName, onFinish func(domain.StepName, StepOutcome)) ([]StepOutcome, error)
	Approve(ctx context.Context, sessionID, principal, rationale string) (StepOutcome, error)
	Reject(ctx context.Context, sessionID, principal, rationale string) (StepOutcome, error)
	// Finalize verifies the aggregated run-level evidence chain and returns its
	// root hash and entries for the provenance note (§9).
	Finalize() (root string, entries []domain.EvidenceEntry, err error)
}

// PushFunc performs the fast-forward-back, origin push, and note write once the
// push action is approved. The Runner supplies it to the KernelFactory.
type PushFunc func(ctx context.Context) (domain.StepResult, error)

// KernelFactory builds a fresh Kernel for a single run.
type KernelFactory interface {
	New(policy domain.ResolvedPolicy, sc StepContext, priors *[]domain.Finding, push PushFunc) (Kernel, error)
}

// Forge is a code-hosting provider (GitHub via gh, …) used to open a pull
// request and read CI status after a passing push. It is optional: a nil Forge
// (or one that reports Available() == false) simply skips PR creation — the
// push and its provenance are unaffected.
type Forge interface {
	// Available reports whether the forge is usable (CLI installed, authed).
	Available() bool
	// EnsurePR opens a PR for branch onto base if none is open, else returns
	// the existing one. base "" means the forge's default branch. Idempotent.
	EnsurePR(ctx context.Context, branch, base string) (domain.PRInfo, error)
	// Comment posts (or updates) the warden gate-result comment on branch's PR.
	// It is sticky: repeated passing pushes update one comment rather than
	// stacking new ones.
	Comment(ctx context.Context, branch, body string) error
	// Checks returns the CI status for branch's pull request.
	Checks(ctx context.Context, branch string) (domain.CIStatus, error)
	// PublishStatus reports the gate verdict on a commit as a forge status, so
	// branch protection can see a gate that ran outside the forge's CI. It is
	// opt-in (see domain.StatusConfig) and best-effort: a failure to publish
	// never unwinds a push that already succeeded.
	PublishStatus(ctx context.Context, sha, state, statusContext, description string) error
}

// ApprovalRequest is what the Runner shows an Approver when the run reaches its
// approval gate — the accumulated findings and the steps that produced them.
type ApprovalRequest struct {
	Hook     domain.Hook
	Branch   string
	Steps    []domain.StepName
	Findings []domain.Finding
	Risk     domain.Risk
	// Profile is the compliance profile the run's policy was resolved under,
	// or nil without one. An approver on an agent surface reads it to decide
	// whether it may answer at all.
	Profile *domain.ResolvedProfile
}

// Decision is an approver's answer.
type Decision struct {
	Approved  bool
	Principal string
	Rationale string
	// Channel says how the answer was obtained: an interactive terminal, the
	// TUI, or automatically. Each approver sets its own. An approver that
	// leaves it empty is recorded as domain.ApprovalAuto — the weakest claim —
	// because nothing says anyone was asked.
	Channel domain.ApprovalChannel
	// NeedsHuman means the approver did not decide: it may not satisfy this
	// gate, and a person must. Approved is false with it. The run ends
	// needs_approval rather than rejected, and Rationale says how to approve.
	NeedsHuman bool
}

// approvalRef is the record of an approval gate that required a decision.
func (d Decision) approvalRef() domain.ApprovalRef {
	ch := d.Channel
	if ch == "" || ch == domain.ApprovalNone {
		ch = domain.ApprovalAuto
	}
	return domain.ApprovalRef{Required: true, Channel: ch, Principal: d.Principal}
}

// StepCache memoizes passing steps by their declared inputs so an unchanged
// step can be skipped on a later run (§4.4). It is optional: a nil cache simply
// runs every step. Implementations must be safe for concurrent use, since steps
// in a parallel batch consult it at once.
type StepCache interface {
	// Fingerprint hashes the contents of files under dir matching globs, or ""
	// when nothing matches (the step is then not cached this run).
	Fingerprint(dir string, globs []string) string
	// Seen reports whether key was recorded by a prior passing run.
	Seen(key string) bool
	// Record marks key as passed. Best-effort: a store failure is ignored.
	Record(key string)
}

// SBOM collects the dependency lockfiles in the commit a record attests, so a
// run record can carry a signed fingerprint of its dependency sets. rev is that
// commit, resolved in the repository at dir; the manifest comes from its tree,
// never from files a step left in the worktree. It is optional: a nil SBOM
// leaves records without a dependency manifest.
type SBOM interface {
	Collect(dir, rev string) []domain.DependencyManifest
}

// DepDriftDetector reports dependency directories exposed into a worktree that
// came from an install no longer matching the commit's lockfile.
//
// The live checkout is deliberately not a parameter: which directory the deps
// came from is the git layer's business, and the runner should not have to
// know that warden exposes them from the working copy at all.
//
// Optional, and best-effort even when set — nothing detected is reported as no
// drift, never as verified clean.
type DepDriftDetector interface {
	DetectDepDrift(worktreeDir, rev string) []domain.DepDrift
}

// BuildCacheHold is one run's hold on the build cache.
type BuildCacheHold interface {
	// Release ends the hold, whoever else has Lock open.
	Release()
	// Lock is the open file that carries the hold, for the processes that
	// write the cache to inherit: if warden is killed, the hold then lasts as
	// long as they do. Nil when there is no such file.
	Lock() *os.File
}

// BuildCache guards a checkout's build cache (see BuildCacheDir) and bounds the
// caches of all checkouts of its repository together.
//
// Runs of one checkout use the cache one after the other, never at once: they
// check different content, and a toolchain's output directory holds one build.
// A run, and the removal that bounds the cache, each take it alone and never
// wait: a run that finds it busy builds cold, a removal leaves it for later.
//
// It is optional, and best-effort even when set. Losing the cache costs a cold
// rebuild and nothing else, so nothing here can fail a run or change its
// verdict.
type BuildCache interface {
	// Hold takes the cache at dir for one run alone, without waiting. busy
	// reports that another run or a removal has it; hold is nil unless the
	// cache was taken.
	Hold(dir string) (hold BuildCacheHold, busy bool, err error)
	// Trim bounds the caches of the repository that the cache at dir belongs
	// to, and never removes one that a run holds. The error is informational
	// only.
	Trim(dir string) error
}

// Signer produces detached signatures over provenance payloads. It is optional:
// a nil Signer leaves run records unsigned, and a signing failure never fails a
// run by default — the note is still written, just without a signature (§9),
// unless signing.required says otherwise.
type Signer interface {
	// PublicKey is the public key that verifies this signer's signatures, in
	// whatever encoding Algorithm implies. It is written into the record before
	// signing so the key is bound into its own signature.
	PublicKey() string
	// Sign returns the signature over payload.
	Sign(payload []byte) (string, error)
	// Algorithm names the scheme, matching domain.Algorithm*. It is recorded
	// BEFORE the payload is computed, so a signature always covers a statement of
	// which scheme produced it — a record cannot be re-labeled after signing.
	Algorithm() string
}

// Approver resolves the run's approval gate. Interactive delivery shows a TUI;
// agent surfaces answer programmatically; the default auto-approves clean runs.
type Approver interface {
	Approve(ctx context.Context, req ApprovalRequest) (Decision, error)
}

// StepPhase marks a point in a step's lifecycle for progress reporting.
type StepPhase string

const (
	StepStarted  StepPhase = "started"
	StepFinished StepPhase = "finished"
	// StepOutput carries one line a running step emitted on stdout/stderr, for a
	// live output tail. These events are best-effort — a UI may drop them under
	// load — so they must never carry state the run depends on.
	StepOutput StepPhase = "output"
)

// StepEvent is emitted as the pipeline advances so a live UI can render
// progress. Result is meaningful only when Phase is StepFinished; Line only
// when Phase is StepOutput.
type StepEvent struct {
	Step   domain.StepName
	Phase  StepPhase
	Result domain.StepResult
	Line   string
}

// MultiObserver fans step events to several observers (e.g. the local TUI plus
// the attach socket). Nil elements are skipped.
type MultiObserver []Observer

// OnStep forwards to each non-nil observer.
func (m MultiObserver) OnStep(e StepEvent) {
	for _, o := range m {
		if o != nil {
			o.OnStep(e)
		}
	}
}

// Observer receives step lifecycle events during a run. It is optional; a nil
// Observer means no progress reporting (the non-interactive path). During a
// parallel batch, OnStep may be called concurrently from several goroutines, so
// an implementation must be safe under concurrent calls and must not block
// beyond a quick channel send.
type Observer interface {
	OnStep(StepEvent)
}

// DependencyFreeGit creates worktrees without exposing host-installed packages.
// Container execution requires it, including on each parallel clone.
type DependencyFreeGit interface {
	SeedDependencyFreeWorktree(hook domain.Hook, branch string) (Worktree, error)
	// SeedDependencyFreeSnapshot creates one at commit base whose index and
	// files are tree, a working-tree snapshot already in the object store.
	SeedDependencyFreeSnapshot(base, tree string) (Worktree, error)
	// SnapshotDiffStats reports the paths tree changes relative to base.
	SnapshotDiffStats(base, tree string) (domain.DiffStats, error)
}
