package service

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/git"
)

// recheckPlan is what a re-attestation re-runs, and the facts its note
// records (ADR 0013 §1-§4).
type recheckPlan struct {
	steps      []domain.StepName // S: the commit-scoped steps target requires
	base       string            // target's trusted base, the diff's base
	branch     string            // the reviewed branch the rules are matched on
	sourceNote string            // the object id of source's note, hash-verified
	scope      domain.Fingerprint
	// toFetch is set when a reason is not about target but about what this
	// clone could not read: the commands that would bring it.
	toFetch []string
}

// planRecheck decides whether target can be re-attested from source by
// re-running the commit-scoped steps, with the same functions verify
// recomputes the note with, so the two cannot disagree. why names every
// reason it cannot; empty means plan is ready to run.
func (s *Service) planRecheck(target, source string, src *domain.RunRecord, runner string) (plan recheckPlan, why []string) {
	add := func(format string, args ...any) { why = append(why, fmt.Sprintf(format, args...)) }
	unread := func(fetch, format string, args ...any) {
		add(format, args...)
		plan.toFetch = append(plan.toFetch, fetch)
	}
	history := "git fetch " + s.remote + " (with --unshallow in a shallow clone)"
	files := "git archive " + shortSHA(target) + " >" + os.DevNull + " (a partial clone's files)"
	if runner == "" {
		add("no --runner was declared: a re-run reuses the source run's verdicts only under a matching fingerprint, runner included")
	}
	if src.ReattestedFrom != "" || src.CarriedOriginal != nil {
		add("the source note of %s is itself a re-attestation: only a run's own record is carried", shortSHA(source))
		return plan, why
	}

	a, err := s.defaultAnchor()
	switch {
	case err != nil:
		unread(history, "cannot find the trusted anchor: %v", err)
		return plan, why
	case a.sha == "":
		unread(history, "%s", a.why)
		return plan, why
	}
	base, err := s.baseAgainst(target, a)
	switch {
	case err != nil:
		unread(history, "cannot find %s's trusted base: %v", shortSHA(target), err)
		return plan, why
	case base.base == "":
		unread(history, "%s has no trusted base: %s", shortSHA(target), base.why)
		return plan, why
	}
	plan.base = base.base
	if plan.branch, err = s.reviewedBranch(); err != nil {
		unread("git remote set-head "+s.remote+" --auto", "%v", err)
		return plan, why
	}

	// What target's own change requires, and which of it is commit-scoped.
	cfg, _, err := s.configurationAt(target)
	if err != nil {
		unread(files, "the configuration at %s cannot be read: %v", shortSHA(target), err)
		return plan, why
	}
	diff, err := s.repo.VerifiedDiffStatsBetween(plan.base, target)
	if err != nil {
		unread(files, "cannot read the change %s..%s: %v", shortSHA(plan.base), shortSHA(target), err)
		return plan, why
	}
	required := application.EffectivePolicy(cfg, domain.PrePush, plan.branch, diff)
	bases, err := s.trustedBases(a, target, source)
	if err != nil {
		unread(history, "%v", err)
		return plan, why
	}
	plan.steps = domain.CommitScopedSteps(withBases(required, bases))
	rel := &domain.RunRecord{ReattestedFrom: source, CarriedOriginal: src}
	origScoped, _ := s.commitScopedOfRun(target, rel, &a)
	carried := withoutSteps(src.StepsRun, origScoped)
	for _, st := range required.Steps {
		if !slices.Contains(carried, st) && !slices.Contains(plan.steps, st) {
			add("%s is required by %s's change (%s..%s) and the carried run never checked it", st, shortSHA(target), shortSHA(plan.base), shortSHA(target))
		}
	}
	if len(plan.steps) == 0 {
		add("nothing %s requires is commit-scoped, so there is nothing to re-run; run the gate on it", shortSHA(target))
	}

	// The carried run's verdicts are reused only from the environment that
	// would reach them now (ADR 0013 §2).
	scope := src.TreeScope
	switch {
	case scope == nil:
		add("the source run has no tree scope: it was not proven with --proof-key tree, so nothing ties its verdicts to an environment")
	case !scope.BindsOperatorConfig():
		add("the source run's tree scope is version %d, which binds no operator configuration", scope.Version)
	case !src.TreeScopeSigned():
		add("the source run's tree scope signature does not verify")
	case scope.Tree != s.treeOf(target):
		add("the source run's tree scope names another tree")
	case runner != "":
		if s.toolchain == nil {
			add("this warden cannot observe the toolchain")
			break
		}
		want, err := application.ComputeFingerprint(required, s.version, runner, s.toolchain)
		if err != nil {
			add("cannot compute this machine's fingerprint: %v", err)
			break
		}
		if mm := scope.Fingerprint.Mismatches(want); len(mm) > 0 {
			add("the source run's fingerprint differs from this machine's: %v", mm)
		}
		plan.scope = want
	}

	// P's note, read once by its object id and hash-verified (#455, #457).
	obj, blob, err := s.repo.ReadNoteOf(source)
	switch {
	case err != nil:
		unread("git fetch "+s.remote+" "+git.NotesRef+":"+git.NotesRef, "the source note cannot be read: %v", err)
	case obj == nil || obj.HashedID == "" || obj.HashedID != blob:
		add("the source note of %s does not hash to its object id", shortSHA(source))
	case !sameRecord(obj.Record, src):
		add("the source note of %s changed while it was judged", shortSHA(source))
	default:
		plan.sourceNote = blob
	}
	return plan, why
}

// expectedRunner is the runner this machine has to be for src's verdicts to be
// reused, when the runner setting and not the caller answers for it.
func (s *Service) expectedRunner(src *domain.RunRecord, declared string) string {
	if declared != "" || s.runner.RunnerIdentity == nil || src.TreeScope == nil {
		return ""
	}
	return src.TreeScope.Fingerprint.Runner
}

// reattestByRerun re-runs the commit-scoped steps against target and
// writes the composed note only if every one passes (ADR 0013 §1).
//
// declWhy says why a tree_safe declaration is among the uncarried steps
// (#440); every refusal keeps it, so the reader still learns which trusted
// base did not vouch for the declaration.
func (s *Service) reattestByRerun(target, source string, src *domain.RunRecord, uncarried []domain.StepName, declWhy []string, opts ReattestOptions) (ReattestResult, error) {
	refused := ReattestResult{Target: target, Source: source, NotRechecked: uncarried, Refused: true}
	refuse := func(why ...string) ReattestResult {
		refused.RecheckWhy = append(slices.Clone(declWhy), why...)
		return refused
	}
	src = src.Root()
	// Under the setting this machine has to be the source's runner. It is asked
	// about the target, before the steps and after them.
	expect := s.expectedRunner(src, opts.Runner)
	if expect != "" {
		opts.Runner = expect
	}
	plan, why := s.planRecheck(target, source, src, opts.Runner)
	if len(why) > 0 {
		return refuse(why...), nil
	}
	orig := *src
	scope := plan.scope
	saved := s.runner.Settings
	defer func() { s.runner.Settings = saved }()
	st := &s.runner.Settings
	st.AttestOnly, st.Commit = true, target
	st.OnlySteps, st.DiffBase, st.PolicyBranch = plan.steps, plan.base, plan.branch
	st.ProofKey, st.RunnerID, st.ExpectRunner = "", "", expect
	st.ExpectedPushBranch, st.ExpectedPushTip = "", ""
	st.KeepNoteLocal = !opts.Push
	st.ComposeRecord = func(rec *domain.RunRecord) error {
		rec.ReattestedFrom = source
		rec.CarriedOriginal = &orig
		rec.Rechecked = slices.Clone(plan.steps)
		rec.RecheckBase = plan.base
		rec.SourceNote = plan.sourceNote
		rec.RecheckScope = &scope
		rec.CoversFrom = ""
		rec.TreeScope = nil
		return nil
	}
	res, err := s.runner.Run(context.Background(), domain.PrePush)
	if err != nil || res.Outcome != domain.OutcomePassed {
		reason := fmt.Sprintf("re-running %s on %s did not pass (%s)", joinSteps(plan.steps), shortSHA(target), res.Outcome)
		if err != nil {
			reason += ": " + err.Error()
		}
		return refuse(reason), nil
	}
	wrote := ReattestResult{Target: target, Source: source, Wrote: true, Rechecked: plan.steps}
	if opts.Push && res.Provenance != "published" {
		return wrote, fmt.Errorf("the re-run passed, but its note is not published: %s", strings.Join(res.Warnings, "; "))
	}
	if wrote.Yielded, err = s.whatYielded(target); err != nil || wrote.Yielded != "" {
		return wrote, err
	}
	note, err := s.repo.ReadNote(target)
	if err != nil || note == nil {
		return ReattestResult{}, fmt.Errorf("the re-run passed but its note cannot be read back: %v", err)
	}
	if obstacles := s.reattestRecheckObstacles(target, note); len(obstacles) > 0 {
		return ReattestResult{}, fmt.Errorf("the rechecked note written for %s does not hold: %v", shortSHA(target), obstacles)
	}
	return wrote, nil
}
