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
	// Verdict is how the run ended: domain.LanePassed, LaneFailed or
	// LaneBlocked. Empty when the run reached no verdict.
	Verdict string
	// Platforms are those a result was written for; Unpublished says why one
	// of them did not reach the remote.
	Platforms   []string
	Unpublished []string
}

// RunLane runs the steps listed under steps.<lane> on HEAD in a disposable
// worktree and writes and publishes one signed record of how it ended per
// platform of those steps. A run that did not pass is recorded too, so that it
// replaces an earlier pass. One that reaches no verdict (an error of warden's
// own, an interrupt) records nothing. RunLane moves no branch, writes no push
// note and waits for no gate queue: whoever schedules it decides when it runs.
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
	head, err := r.Git.HeadSHA()
	if err != nil {
		return res, err
	}
	// The run is about the commit, so its configuration is the commit's: an
	// edit in the checkout changes neither the steps nor their commands.
	load := r.Configs.Load
	if r.ConfigAt != nil {
		load = func() (domain.Config, error) { return r.ConfigAt(head) }
	}
	cfg, err := load()
	if err != nil {
		return res, err
	}
	host := runtime.GOOS + "/" + runtime.GOARCH
	var steps []domain.StepName
	for _, s := range cfg.Steps[lane] {
		want, have := cfg.Platforms[string(s)], host
		if cfg.Execution.ContainerEnabled() && cfg.Commands[string(s)] != "" {
			if domain.ContainerPlatform(want) {
				have = want // the engine is asked for it
			} else {
				have = containerPlatform(cfg.Execution)
			}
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
	res.Commit = head
	diff, err := r.diffForRisk(domain.PrePush, branch, cfg.PR.Base)
	if err != nil {
		return res, err
	}
	// The lane's steps in the push's place, without the rules: those say when
	// a push needs approval, an agent or a fix, and a lane run has no use for
	// any of them. No step's earlier result is taken from the step cache or a
	// prediction.
	only := cfg
	only.Steps = map[string][]domain.StepName{domain.PrePush.ConfigKey(): steps}
	only.Rules, only.Cache, only.PredictiveCache = nil, nil, nil
	resolved := EffectivePolicy(only, domain.PrePush, branch, diff)
	resolved.ConfigurationDigest, _ = domain.DigestJSON(cfg)

	// A scheduled run uses the build cache as a push does. A release result is
	// what ships on, so a release run goes without it (ADR 0025).
	cache := &heldBuildCache{}
	if lane != domain.LaneRelease {
		cache = r.holdBuildCache(resolved) // before the worktree exists
	}
	defer cache.release()
	wt, err := r.seedWorktreeAt(domain.PrePush, res.Commit, resolved)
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
	if ctx.Err() != nil {
		return res, ctx.Err() // interrupted: no verdict on the commit
	}
	if res.Verdict, err = laneVerdict(run, wt, res.Commit); err != nil {
		return res, err
	}
	res.RunResult = r.result(run, "")

	record, err := r.buildRecord(kernel, run, domain.ApprovalRef{})
	if err != nil {
		return res, err
	}
	record.Lane, record.LaneCommit, record.LaneVerdict = lane, res.Commit, res.Verdict
	record.StepOutcomes = run.StepOutcomes()
	var platforms []string
	record.StepPlatforms, platforms = lanePlatforms(cfg, record, host)
	if r.SBOM != nil {
		record.Dependencies = r.SBOM.Collect(wt.Dir(), res.Commit)
	}
	r.attachDrift(record, wt.Dir(), res.Commit)
	if reason := r.sign(record); reason != "" {
		return res, fmt.Errorf("the result could not be signed, so nothing was recorded: %s", reason)
	}
	if notice := r.signTimings(record); notice != "" {
		res.Warnings = append(res.Warnings, notice)
	}
	res.Record = record
	_ = r.Git.AnchorAttested(res.Commit)
	res.Platforms = platforms
	for _, platform := range res.Platforms {
		if err := store.WriteLaneResult(res.Commit, platform, *record); err != nil {
			return res, fmt.Errorf("the run %s, but its result could not be written: %w", res.Verdict, err)
		}
		if err := store.PushLaneResults(r.Settings.Remote, platform); err != nil {
			res.Unpublished = append(res.Unpublished, strings.TrimSpace(err.Error()))
		}
	}
	return res, nil
}

// laneVerdict is how the validated run ended. A run that may not count as a
// pass is ended here, with the reason as its message.
func laneVerdict(run *domain.Run, wt Worktree, commit string) (string, error) {
	switch {
	case run.IsTerminal() && run.Blocker() != domain.BlockerNone:
		return domain.LaneBlocked, nil
	case run.IsTerminal():
		return domain.LaneFailed, nil
	case run.RequiresApproval():
		return domain.LaneBlocked, run.Reject("a step asks for a person's approval, which a scheduled or release run cannot give")
	}
	head, err := wt.HeadSHA()
	if err != nil {
		return "", err
	}
	dirty, err := wt.TrackedDirty()
	if err != nil {
		return "", err
	}
	if dirty || head != commit {
		return domain.LaneFailed, run.Reject("a step changed the commit or its files, so its pass is not about the commit")
	}
	return domain.LanePassed, run.Pass()
}

// containerPlatform is the platform of a container step that declares none:
// the configured one, or else linux on the machine's architecture.
func containerPlatform(e domain.ExecutionConfig) string {
	if e.Platform != "" {
		return e.Platform
	}
	return "linux/" + runtime.GOARCH
}

// lanePlatforms is the platform of each step of the run, and the platforms the
// record goes to. A step that ran in a container has its environment; one that
// was not reached ran nowhere, and counts for the platform it would have had,
// so that a failure replaces the pass on that platform.
func lanePlatforms(cfg domain.Config, record *domain.RunRecord, host string) (of map[domain.StepName]string, platforms []string) {
	// What the engine gave a step that declares nothing says more than a guess.
	unreached := containerPlatform(cfg.Execution)
	for s := range record.Environments {
		if cfg.Platforms[string(s)] == "" {
			unreached = record.Environments[s].Platform
		}
	}
	of = map[domain.StepName]string{}
	all := map[string]bool{}
	for _, s := range record.StepsRun {
		platform := host
		if env, ok := record.Environments[s]; ok {
			platform = env.Platform
		} else if cfg.Execution.ContainerEnabled() && cfg.Commands[string(s)] != "" {
			platform = unreached
			if want := cfg.Platforms[string(s)]; domain.ContainerPlatform(want) {
				platform = want
			}
		}
		of[s], all[platform] = platform, true
	}
	return of, slices.Sorted(maps.Keys(all))
}
