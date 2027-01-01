package git

import (
	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// Adapter wraps a *Repo to satisfy application.Git, bridging the git package's
// concrete methods to the port's vocabulary (e.g. staged-diff stats, worktree
// interfaces). Keeping the port thin here keeps the git package free of any
// application-layer types except the shared domain vocabulary.
type Adapter struct{ repo *Repo }

// NewAdapter returns an application.Git backed by repo.
func NewAdapter(repo *Repo) *Adapter { return &Adapter{repo: repo} }

// Root exposes the repo root so the Runner can locate .warden.yaml.
func (a *Adapter) Root() string { return a.repo.Dir }

func (a *Adapter) CurrentBranch() (string, error)       { return a.repo.CurrentBranch() }
func (a *Adapter) HeadSHA() (string, error)             { return a.repo.HeadSHA() }
func (a *Adapter) MergeBase(ref string) (string, error) { return a.repo.MergeBase(ref) }
func (a *Adapter) DiffStats(base string) (domain.DiffStats, error) {
	return a.repo.DiffStats(base)
}

// MergeBaseOf implements application.Git.
func (a *Adapter) MergeBaseOf(commit, ref string) (string, error) {
	return a.repo.MergeBaseOf(commit, ref)
}

// DiffStatsBetween implements application.Git.
func (a *Adapter) DiffStatsBetween(base, commit string) (domain.DiffStats, error) {
	return a.repo.DiffStatsBetween(base, commit)
}

// StagedDiffStats reports the index's change stats (the git package names this
// StagedPaths, but it returns full DiffStats).
func (a *Adapter) StagedDiffStats() (domain.DiffStats, error) { return a.repo.StagedPaths() }

// DefaultBranchRef exposes the remote's default head as a diff base.
func (a *Adapter) DefaultBranchRef(remote string) (string, error) {
	return a.repo.DefaultBranchRef(remote)
}

// EmptyTree exposes the empty-tree object as the last-resort diff base.
func (a *Adapter) EmptyTree() (string, error) { return a.repo.EmptyTree() }

// GitDir exposes the repository's .git directory to the application layer.
func (a *Adapter) GitDir() (string, error) { return a.repo.GitDir() }

func (a *Adapter) SeedWorktreeFromHead(materializeDeps bool) (application.Worktree, error) {
	wt, err := a.repo.CreateWorktreeFromHead(materializeDeps)
	if err != nil {
		return nil, err
	}
	return worktreeAdapter{wt}, nil
}

func (a *Adapter) SeedWorktreeFromBranch(branch string, materializeDeps bool) (application.Worktree, error) {
	wt, err := a.repo.CreateWorktreeFromBranch(branch, materializeDeps)
	if err != nil {
		return nil, err
	}
	return worktreeAdapter{wt}, nil
}

func (a *Adapter) FastForwardTo(branch, sha, expectedTip string) error {
	return a.repo.FastForwardTo(branch, sha, expectedTip)
}
func (a *Adapter) Push(remote, branch string, force domain.PushForce) error {
	return a.repo.Push(remote, branch, force)
}
func (a *Adapter) PushRewritesHistory(remote, branch string) (bool, error) {
	return a.repo.PushRewritesHistory(remote, branch)
}
func (a *Adapter) RewritesRemoteAt(remote, branch, sha string) (bool, error) {
	return a.repo.RewritesRemoteAt(remote, branch, sha)
}
func (a *Adapter) PushSpanBase(remote, branch string) (string, error) {
	return a.repo.PushSpanBase(remote, branch)
}
func (a *Adapter) SpanTrailers(base, head string) ([]domain.CommitTrailers, error) {
	return a.repo.SpanTrailers(base, head)
}
func (a *Adapter) UnmergedRemoteCommits(remote, branch string) ([]string, error) {
	return a.repo.UnmergedRemoteCommits(remote, branch)
}
func (a *Adapter) WriteNote(sha string, rec domain.RunRecord) error {
	return a.repo.WriteNote(sha, rec)
}
func (a *Adapter) AnchorAttested(sha string) error { return a.repo.AnchorAttested(sha) }

// WriteLaneResult and PushLaneResults implement application.LaneStore.
func (a *Adapter) WriteLaneResult(sha, platform string, rec domain.RunRecord) error {
	return a.repo.WriteLaneResult(sha, platform, rec)
}
func (a *Adapter) PushLaneResults(remote, platform string) error {
	return a.repo.PushLaneResults(remote, platform)
}

// CommitTree implements application.Git.
func (a *Adapter) CommitTree(rev string) (string, error) { return a.repo.TreeSHA(rev) }

// FullScopeAnchor implements application.Git: a best-effort notes fetch, then
// the first-parent walk. The fetch refspec is not forced, so git refuses it
// unless it fast-forwards the local ref: a local note not yet published makes
// it fail and leaves the ref untouched, never discarded.
func (a *Adapter) FullScopeAnchor(remote, rev string, limit int, accept func(application.AnchorCandidate) bool) (application.AnchorCandidate, bool, error) {
	if remote != "" {
		_ = a.repo.FetchNotes(remote)
	}
	c, found, err := a.repo.FirstNotedAncestor(rev, limit, func(c NotedCandidate) bool {
		return accept(application.AnchorCandidate(c))
	})
	return application.AnchorCandidate(c), found, err
}
func (a *Adapter) NotedCommit(sha string) (application.AnchorCandidate, bool, error) {
	c, found, err := a.repo.NotedCommit(sha)
	return application.AnchorCandidate(c), found, err
}
func (a *Adapter) PushNotes(remote string, commits ...string) error {
	return a.repo.PushNotes(remote, commits...)
}
func (a *Adapter) WriteLocalNote(sha string, rec domain.RunRecord) error {
	return a.repo.WriteLocalNote(sha, rec)
}
func (a *Adapter) PromoteLocalNote(sha, blob string) error {
	return a.repo.PromoteLocalNote(sha, blob)
}
func (a *Adapter) PushAnchor(remote, sha string) error {
	return a.repo.PushAnchor(remote, sha)
}

// worktreeAdapter adapts *Worktree to application.Worktree (Dir field → method).
type worktreeAdapter struct{ wt *Worktree }

func (w worktreeAdapter) Dir() string                 { return w.wt.Dir }
func (w worktreeAdapter) HeadSHA() (string, error)    { return w.wt.HeadSHA() }
func (w worktreeAdapter) TrackedDirty() (bool, error) { return w.wt.TrackedDirty() }
func (w worktreeAdapter) DiffSince() (string, error)  { return w.wt.DiffSince() }
func (w worktreeAdapter) Remove() error               { return w.wt.Remove() }

func (w worktreeAdapter) TreeState() (domain.TreeState, error) { return w.wt.TreeState() }

func (w worktreeAdapter) ChangeSnapshot() (domain.WorktreeSnapshot, error) {
	return w.wt.ChangeSnapshot()
}

func (w worktreeAdapter) Clone(materializeDeps bool) (application.Worktree, error) {
	clone, err := w.wt.Clone(materializeDeps)
	if err != nil {
		return nil, err
	}
	return worktreeAdapter{clone}, nil
}

// DetectDepDrift implements application.DepDriftDetector. The live checkout is
// supplied from the adapter's own repo, so callers never need to know that
// warden exposes dependencies from the working copy rather than reinstalling.
func (a *Adapter) DetectDepDrift(worktreeDir, rev string) []domain.DepDrift {
	return DetectDepDrift(worktreeDir, rev, a.repo.Dir)
}

// SeedDependencyFreeWorktree copies the adapter, so parallel clones inherit
// the no-host-dependencies setting without mutating the shared repository.
func (a *Adapter) SeedDependencyFreeWorktree(hook domain.Hook, branch string) (application.Worktree, error) {
	clean := a.dependencyFree()
	if hook == domain.PreCommit {
		return clean.SeedWorktreeFromHead(false)
	}
	return clean.SeedWorktreeFromBranch(branch, false)
}

// SeedDependencyFreeSnapshot creates a dependency-free worktree holding a
// working-tree snapshot (tree) on top of its base commit.
func (a *Adapter) SeedDependencyFreeSnapshot(base, tree string) (application.Worktree, error) {
	wt, err := a.dependencyFree().repo.CreateWorktreeAtSnapshot(base, tree, false)
	if err != nil {
		return nil, err
	}
	return worktreeAdapter{wt}, nil
}

// SnapshotDiffStats reports the paths a working-tree snapshot changes.
func (a *Adapter) SnapshotDiffStats(base, tree string) (domain.DiffStats, error) {
	return a.repo.SnapshotPaths(base, tree)
}

// dependencyFree is a copy of the adapter whose worktrees expose no
// host-installed packages.
func (a *Adapter) dependencyFree() *Adapter {
	repo := a.repo.withoutSession()
	repo.skipDependencyExposure = true
	return NewAdapter(repo)
}
