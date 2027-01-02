package service

import (
	"context"
	"fmt"
	"strings"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// ReattestCheckResult is what `reattest --check` found (#600).
type ReattestCheckResult struct {
	// Would says nothing stands in the way of reattest finding Source.
	Would      bool                `json:"would_carry"`
	Source     string              `json:"source"`
	Conditions []ReattestCondition `json:"conditions"`
	// Steps are the commit-scoped steps reattest would run again.
	Steps []domain.StepName `json:"rerun"`
}

// ReattestCondition is one thing reattest needs. State is "met", "not met" or
// "not checked"; Why is set for the last two.
type ReattestCondition struct {
	Name  string `json:"name"`
	State string `json:"state"`
	Why   string `json:"why,omitempty"`
}

// ReattestCheckOptions are the caller's choices. Tree is the tree the merge
// would have, or anything that names it; Runner is as for reattest.
type ReattestCheckOptions struct {
	Tree   string
	Runner string
}

// The conditions a check reports, and their states.
const (
	condSource = "source note"
	condTree   = "tree"
	condRerun  = "re-run"

	stateMet       = "met"
	stateNotMet    = "not met"
	stateUnchecked = "not checked"
)

func (r *ReattestCheckResult) add(name, state string, why ...string) {
	r.Conditions = append(r.Conditions, ReattestCondition{Name: name, State: state, Why: strings.Join(why, "; ")})
	if state == stateNotMet {
		r.Would = false
	}
}

// ReattestCheck says whether reattest would carry source's gate over to a
// commit with source's tree, without writing anything: no note is fetched or
// written, and no worktree is added. It decides with reattest's own functions,
// source standing in for the merge commit, which has its tree and, while the
// default branch does not move, its trusted base.
//
// It cannot say how the steps that run again will end.
func (s *Service) ReattestCheck(ctx context.Context, source string, opts ReattestCheckOptions) (ReattestCheckResult, error) {
	res := ReattestCheckResult{Would: true, Steps: []domain.StepName{}}
	sha, err := s.repo.ResolveSHA(source)
	if err != nil {
		return res, fmt.Errorf("resolve %q: %w", source, err)
	}
	res.Source = sha
	tree, err := s.repo.TreeSHA(sha)
	if err != nil {
		return res, fmt.Errorf("tree of %s: %w", sha, err)
	}
	trust, err := s.reattestSourceSet()
	if err != nil {
		return res, err
	}
	src, why := s.sourceNote(sha, trust)
	switch {
	case !trust.Judges():
		res.add(condSource, stateNotMet, "no signing key and no trusted_keys in .warden.yaml: nothing identifies a validated commit")
	case why != "":
		res.add(condSource, stateNotMet, why)
	case src.Statement != nil:
		res.add(condSource, stateNotMet, refuseStatementSource(sha, sha).RecheckWhy...)
	default:
		res.add(condSource, stateMet)
	}

	if opts.Tree == "" {
		res.add(condTree, stateUnchecked, "no --tree: whether the merge will have "+shortSHA(sha)+"'s tree is not known")
	} else {
		want, err := s.repo.TreeSHA(opts.Tree)
		if err != nil {
			// A forge's test merge need not be fetched: a full id still compares.
			if len(opts.Tree) != len(tree) || strings.Trim(opts.Tree, "0123456789abcdef") != "" {
				return res, fmt.Errorf("--tree %q: %w", opts.Tree, err)
			}
			want = opts.Tree
		}
		if want == tree {
			res.add(condTree, stateMet)
		} else {
			res.add(condTree, stateNotMet, "tree "+shortSHA(want)+" is not "+shortSHA(sha)+"'s tree "+shortSHA(tree))
		}
	}

	if !res.sourceMet() {
		res.add(condRerun, stateUnchecked, "there is no note to carry")
		return res, nil
	}
	uncarried, declWhy := s.notRecheckedWhy(sha, &domain.RunRecord{ReattestedFrom: sha, CarriedOriginal: src.Root()}, nil)
	if len(uncarried) == 0 {
		res.add(condRerun, stateMet)
		return res, nil
	}
	var obstacles []string
	if s.signer == nil {
		obstacles = append(obstacles, "this machine has no signing key, and the record of a re-run must be signed")
	}
	runner := opts.Runner
	if scope := src.Root().TreeScope; runner == "" && s.runner.RunnerIdentity != nil && scope != nil {
		runner = scope.Fingerprint.Runner
		here, err := s.runnerAt(ctx, sha)
		switch {
		case err != nil:
			obstacles = append(obstacles, application.AskedRunner(err).Error())
		case here != runner:
			obstacles = append(obstacles, application.OtherRunner(here, runner).Error())
		}
	}
	plan, why2 := s.planRecheck(sha, sha, src.Root(), runner)
	if obstacles = append(obstacles, why2...); len(obstacles) > 0 {
		res.add(condRerun, stateNotMet, append(declWhy, obstacles...)...)
		return res, nil
	}
	res.Steps = plan.steps
	res.add(condRerun, stateMet)
	return res, nil
}

func (r *ReattestCheckResult) sourceMet() bool {
	return len(r.Conditions) > 0 && r.Conditions[0].State == stateMet
}

// runnerAt asks the runner setting about commit, in a checkout outside the clone.
func (s *Service) runnerAt(ctx context.Context, commit string) (string, error) {
	dir, remove, err := s.repo.ScratchCheckout(commit)
	if err != nil {
		return "", fmt.Errorf("no checkout to ask in: %w", err)
	}
	defer remove()
	return s.runner.RunnerIdentity.Identity(ctx, dir)
}
