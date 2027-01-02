package application

import (
	"context"
	"errors"
	"fmt"

	"go.klarlabs.de/warden/internal/domain"
)

// runnerSettingName is how the setting is called in messages.
const runnerSettingName = "warden.runnerCommand"

// RunnerIdentity tells this machine apart as a runner, for the tree scope of a
// run whose caller named neither a proof key nor a runner. dir is a checkout of
// the commit it is asked about: which tools run can depend on its files.
type RunnerIdentity interface {
	Identity(ctx context.Context, dir string) (string, error)
}

// runnerSetting is what the user's runner setting said for one run.
type runnerSetting struct {
	on  bool
	id  string
	err error
}

// observeRunner asks the runner setting about commit. It is off without one, and
// for a run that has no scope of its own to record: a commit hook, a commit named
// by the caller, or a re-run of some steps, unless that expects a runner.
func (r *Runner) observeRunner(ctx context.Context, hook domain.Hook, commit string) runnerSetting {
	s := r.Settings
	own := s.Commit == "" && s.ComposeRecord == nil && len(s.OnlySteps) == 0 && s.ProofKey != domain.ProofKeyTree && s.RunnerID == ""
	if r.RunnerIdentity == nil || hook != domain.PrePush || !own && s.ExpectRunner == "" {
		return runnerSetting{}
	}
	id, err := r.askRunner(ctx, commit)
	return runnerSetting{on: true, id: id, err: err}
}

// askRunner asks in a checkout of commit made for the question alone. What the
// program leaves there reaches neither the checks nor the user's files, and the
// user's checkout can be on another commit, with another toolchain file.
func (r *Runner) askRunner(ctx context.Context, commit string) (string, error) {
	git, ok := r.Git.(DependencyFreeGit)
	if !ok {
		return "", errors.New("no checkout can be made to ask in")
	}
	wt, err := git.SeedDependencyFreeWorktree(domain.PrePush, commit)
	if err != nil {
		return "", fmt.Errorf("no checkout to ask in: %w", err)
	}
	defer func() { _ = wt.Remove() }()
	return r.RunnerIdentity.Identity(ctx, wt.Dir())
}

// expectRunner refuses a run on another runner than the one it has to be on.
func (r *Runner) expectRunner(now runnerSetting) error {
	want := r.Settings.ExpectRunner
	switch {
	case want == "":
		return nil
	case !now.on:
		return errors.New(runnerSettingName + " is not set")
	case now.err != nil:
		return AskedRunner(now.err)
	case now.id != want:
		return OtherRunner(now.id, want)
	}
	return nil
}

// scopeRunner is the runner to record in the tree scope, or why there is none.
// wanted is false when nobody asked for a scope. The setting is asked again:
// tools replaced while the checks ran are not the ones that ran them.
func (r *Runner) scopeRunner(ctx context.Context, before runnerSetting, commit string) (id, why string, wanted bool) {
	if r.Settings.ProofKey == domain.ProofKeyTree {
		return r.Settings.RunnerID, "", true
	}
	if !before.on || r.Settings.ExpectRunner != "" {
		return "", "", false
	}
	if before.err != nil {
		return "", runnerSettingName + ": " + before.err.Error(), true
	}
	now, err := r.askRunner(ctx, commit)
	switch {
	case err != nil:
		return "", runnerSettingName + ": " + err.Error(), true
	case now != before.id:
		return "", runnerSettingName + " printed something else after the checks than before them", true
	}
	return now, "", true
}

// runnerUnchanged reports whether a passed gate may be reused as far as its
// runner goes. Only a gate under the setting has both a pass and a tree scope,
// so its note is reused only while the setting is there and says the same for
// that commit. A note without a scope claims no runner.
func (r *Runner) runnerUnchanged(ctx context.Context, rec *domain.RunRecord, commit string) bool {
	if rec.TreeScope == nil {
		return true
	}
	now := r.observeRunner(ctx, domain.PrePush, commit)
	return now.on && now.err == nil && now.id == rec.TreeScope.Fingerprint.Runner
}

// OtherRunner is why a run that has to be on runner want is refused on here.
func OtherRunner(here, want string) error {
	return fmt.Errorf("the runner is %s here, not %s (%s)", here, want, runnerSettingName)
}

// AskedRunner is why the runner setting gave no answer.
func AskedRunner(err error) error { return fmt.Errorf("%s: %w", runnerSettingName, err) }
