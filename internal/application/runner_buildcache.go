package application

import (
	"os"
	"path/filepath"

	"go.klarlabs.de/warden/internal/domain"
)

// buildCacheDir resolves the per-clone directory warden roots build caches at.
//
// Best-effort: a repo whose git dir cannot be read simply gets no cache reuse,
// which costs speed and nothing else. It must never fail a run — the gate's
// verdict cannot depend on whether an optimization was available.
func (r *Runner) buildCacheDir() string {
	gitDir, err := r.Git.GitDir()
	if err != nil || gitDir == "" {
		return ""
	}
	return BuildCacheDir(gitDir)
}

// openFailureLogs is where the run keeps failed steps' complete output (#531),
// under the clone's git dir. None under --attest-only: that is how a CI or a
// shared box runs warden, and there a later, less trusted run under the same
// account could read what this one printed; the runner keeps its own output.
// None either when no store is wired or the git dir cannot be resolved.
//
// Logs that cannot be set up are said once, as a run warning, and the run
// goes on without them: they explain a failure, they never decide one.
func (r *Runner) openFailureLogs(run *domain.Run, attestOnly bool) FailureLogSink {
	if r.StepLogs == nil || attestOnly {
		return nil
	}
	gitDir, err := r.Git.GitDir()
	if err != nil || gitDir == "" {
		return nil
	}
	sink, err := r.StepLogs.ForRun(gitDir, run.ID())
	if err != nil {
		run.Warn("failed steps' full output will not be kept for this run: " + err.Error())
		return nil
	}
	return sink
}

// BuildCacheDir is the build-cache directory of the clone whose git dir is
// gitDir. Every surface that reads, bounds or removes the cache resolves it
// here, so they cannot disagree about where it is.
func BuildCacheDir(gitDir string) string {
	return filepath.Join(gitDir, "warden", "build-cache")
}

// heldBuildCache is a run's hold on the build cache. Its zero value is a run
// that builds without one.
type heldBuildCache struct {
	// dir is what the steps get as StepContext.BuildCacheDir. Empty means the
	// run does not have the cache, and its steps build cold.
	dir string
	// notice says why the run builds cold; empty when there is nothing to say.
	notice string
	// lock is what the steps get as StepContext.BuildCacheLock.
	lock *os.File
	// end lets the cache go; nil when nothing is held.
	end func()
}

// release ends the hold. Calling it again does nothing.
func (h *heldBuildCache) release() {
	if h.end != nil {
		h.end()
		h.end = nil
	}
}

// warn passes the notice on to the run.
func (h *heldBuildCache) warn(run *domain.Run) {
	if h.notice != "" {
		run.Warn(h.notice)
	}
}

// holdBuildCache takes the build cache for this run alone. A run must call it
// BEFORE it creates its worktree, and release it only when its steps are over.
//
// Alone, because two runs check different content while a toolchain keeps one
// output per name: the second build replaces what the first one's checks are
// about to judge.
//
// Before the worktree, because cargo decides by file time what is up to date.
// A worktree older than another run's output looks already built, and the
// checks then judge that output. Held from before the worktree exists,
// everything in the cache is older than every file in it. That covers the
// wait for the gate queue too, which comes after the worktree.
//
// A cache that cannot be had is not waited for: the run builds cold. That
// costs speed, never the run or its verdict.
func (r *Runner) holdBuildCache(resolved domain.ResolvedPolicy) *heldBuildCache {
	if onlyContainerChecks(resolved) {
		return &heldBuildCache{}
	}
	dir := r.buildCacheDir()
	if r.BuildCache == nil || dir == "" {
		return &heldBuildCache{dir: dir}
	}
	hold, busy, err := r.BuildCache.Hold(dir)
	if busy {
		return &heldBuildCache{notice: missedCacheNotice(dir)}
	}
	if err != nil {
		return &heldBuildCache{}
	}
	return &heldBuildCache{dir: dir, lock: hold.Lock(), end: hold.Release}
}

// buildCacheBusy is what a run says when another one has the build cache.
const buildCacheBusy = "another warden run is using this checkout's build cache, so this run builds without it and takes longer"

// missedCacheNotice is buildCacheBusy where there is a cache to miss. A
// repository whose toolchain warden does not redirect never has one.
func missedCacheNotice(dir string) string {
	if _, err := os.Stat(dir); err != nil {
		return ""
	}
	return buildCacheBusy
}

// onlyContainerChecks reports whether every step is a check in a container.
// Those never see the build cache, so a watcher that runs only them must not
// keep it from a hook.
func onlyContainerChecks(resolved domain.ResolvedPolicy) bool {
	for _, step := range resolved.Steps {
		if !resolved.ContainerShellCheck(step) {
			return false
		}
	}
	return len(resolved.Steps) > 0
}

// boundBuildCache bounds the repository's build caches once a run is over:
// after its steps and its note, so the measurement is never in a step's critical
// path. On a plain git push, git pushes after it. It is deferred by the public
// entry points and reads nothing of the
// run: the verdict is already decided and cannot depend on whether eviction
// happened, was skipped because the cache was busy, or failed.
func (r *Runner) boundBuildCache() {
	if r.BuildCache == nil {
		return
	}
	if dir := r.buildCacheDir(); dir != "" {
		_ = r.BuildCache.Trim(dir)
	}
}
