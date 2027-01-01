package application

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"

	"go.klarlabs.de/warden/internal/domain"
)

// LaneStore keeps the results of scheduled and release runs (ADR 0025).
type LaneStore interface {
	WriteLaneResult(sha, platform string, rec domain.RunRecord) error
	PushLaneResults(remote, platform string) error
}

// ErrNothingToRunHere is a lane with no step this machine can run. It is an
// error, not a pass: nothing was checked.
var ErrNothingToRunHere = errors.New("nothing to run here")

// LaneResult is a scheduled or release run.
type LaneResult struct {
	RunResult
	Commit string
	// NotHere are the lane's steps that count on another platform.
	NotHere []domain.ElsewhereStep
	// Platforms are those a result was written for; Unpublished says why one
	// of them did not reach the remote.
	Platforms   []string
	Unpublished []string
}

// RunLane runs the steps listed under steps.<lane> on HEAD in a disposable
// worktree and, when they pass, writes and publishes one signed record per
// platform they ran on. It moves no branch, writes no push note and waits for
// no gate queue: whoever schedules it decides when it runs.
func (r *Runner) RunLane(ctx context.Context, lane string) (res LaneResult, err error) {
	defer r.boundBuildCache()
	store, ok := r.Git.(LaneStore)
	if !ok {
		return res, errors.New("this runner cannot keep lane results")
	}
	// Asked before the steps: an unsigned result would be anybody's word, and
	// finding that out after half an hour is too late.
	if r.Signer == nil {
		return res, errors.New("a scheduled or release result must be signed, and no signing key is available")
	}
	cfg, err := r.Configs.Load()
	if err != nil {
		return res, err
	}
	host := runtime.GOOS + "/" + runtime.GOARCH
	var steps []domain.StepName
	for _, s := range cfg.Steps[lane] {
		want, have := cfg.Platforms[string(s)], host
		if cfg.Execution.ContainerEnabled() && cfg.Execution.Platform != "" && cfg.Commands[string(s)] != "" {
			have = cfg.Execution.Platform
		}
		if want != "" && want != have {
			res.NotHere = append(res.NotHere, domain.ElsewhereStep{Step: s, Platform: want})
			continue
		}
		steps = append(steps, s)
	}
	switch {
	case len(cfg.Steps[lane]) == 0:
		return res, fmt.Errorf("%w: no step is listed under steps.%s", ErrNothingToRunHere, lane)
	case len(steps) == 0:
		return res, fmt.Errorf("%w: every step of steps.%s counts on another platform than %s", ErrNothingToRunHere, lane, host)
	}
	branch, err := r.Git.CurrentBranch()
	if err != nil {
		return res, fmt.Errorf("current branch: %w", err)
	}
	if res.Commit, err = r.Git.HeadSHA(); err != nil {
		return res, err
	}
	diff, err := r.diffForRisk(domain.PrePush, branch, cfg.PR.Base)
	if err != nil {
		return res, err
	}
	// The lane's steps in the push's place, without the rules: those say when
	// a push needs approval, an agent or a fix, and a lane run has no use for
	// any of them. Nothing is taken from a cache.
	only := cfg
	only.Steps = map[string][]domain.StepName{domain.PrePush.ConfigKey(): steps}
	only.Rules, only.Cache, only.PredictiveCache = nil, nil, nil
	resolved := EffectivePolicy(only, domain.PrePush, branch, diff)
	resolved.ConfigurationDigest, _ = domain.DigestJSON(cfg)

	cache := r.holdBuildCache(resolved) // before the worktree exists
	defer cache.release()
	wt, err := r.Git.SeedWorktreeFromBranch(res.Commit, resolved.MaterializeDeps)
	if err != nil {
		return res, fmt.Errorf("seed worktree: %w", err)
	}
	defer func() { _ = wt.Remove() }()
	sc := r.withStream(StepContext{Hook: domain.PrePush, BuildCacheDir: cache.dir, BuildCacheLock: cache.lock, WorktreeDir: wt.Dir(), Branch: branch, Diff: diff, Commands: resolved.Commands, SecurityScan: resolved.SecurityScan, Remote: r.Settings.Remote, AttestOnly: true})
	run := r.newRun(domain.PrePush, resolved, branch)
	cache.warn(run)
	kernel, err := r.runValidation(ctx, run, resolved, sc, nil, wt, nil, nil)
	cache.release()
	if err != nil {
		return res, err
	}
	if run.IsTerminal() { // a step failed
		res.RunResult = r.result(run, "")
		return res, nil
	}
	if run.RequiresApproval() {
		return res, errors.New("a step asks for a person's approval, which a scheduled or release run cannot give; nothing was recorded")
	}
	head, err := wt.HeadSHA()
	if err != nil {
		return res, err
	}
	if dirty, err := wt.TrackedDirty(); err != nil || dirty || head != res.Commit {
		return res, errors.Join(errors.New("a step changed the commit or its files, so the result is not about the commit; nothing was recorded"), err)
	}
	if err := run.Pass(); err != nil {
		return res, err
	}
	res.RunResult = r.result(run, "")

	record, err := r.buildRecord(kernel, run, domain.ApprovalRef{})
	if err != nil {
		return res, err
	}
	record.Lane, record.LaneCommit = lane, res.Commit
	record.StepOutcomes = run.StepOutcomes()
	record.StepPlatforms = map[domain.StepName]string{}
	platforms := map[string]bool{}
	for _, s := range record.StepsRun {
		platform := host
		if env, ok := record.Environments[s]; ok {
			platform = env.Platform
		}
		record.StepPlatforms[s], platforms[platform] = platform, true
	}
	if r.SBOM != nil {
		record.Dependencies = r.SBOM.Collect(wt.Dir(), res.Commit)
	}
	if reason := r.sign(record); reason != "" {
		return res, fmt.Errorf("the result could not be signed, so nothing was recorded: %s", reason)
	}
	if notice := r.signTimings(record); notice != "" {
		res.Warnings = append(res.Warnings, notice)
	}
	res.Record = record
	_ = r.Git.AnchorAttested(res.Commit)
	res.Platforms = slices.Sorted(maps.Keys(platforms))
	for _, platform := range res.Platforms {
		if err := store.WriteLaneResult(res.Commit, platform, *record); err != nil {
			return res, fmt.Errorf("the run passed, but its result could not be written: %w", err)
		}
		if err := store.PushLaneResults(r.Settings.Remote, platform); err != nil {
			res.Unpublished = append(res.Unpublished, strings.TrimSpace(err.Error()))
		}
	}
	return res, nil
}
