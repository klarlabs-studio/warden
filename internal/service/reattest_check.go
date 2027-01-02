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

// ReattestCheckResult is what `reattest --check` found (#600).
type ReattestCheckResult struct {
	// Would says nothing stands in the way of reattest finding Source.
	Would bool `json:"would_carry"`
	// CouldNotTell says this clone cannot answer: neither yes nor no.
	CouldNotTell bool   `json:"could_not_tell"`
	Source       string `json:"source"`
	// Carries is the commit whose note reattest would take, which may be
	// another one with Source's tree.
	Carries    string              `json:"carries_from,omitempty"`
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
	stateUnknown   = "could not tell"
	stateUnchecked = "not checked"
)

func (r *ReattestCheckResult) add(name, state string, why ...string) {
	r.Conditions = append(r.Conditions, ReattestCondition{Name: name, State: state, Why: strings.Join(why, "; ")})
}

// answer reads the verdict off the conditions: one that is not met is a no,
// whatever else is unknown.
func (r *ReattestCheckResult) answer() {
	is := func(state string) bool {
		return slices.ContainsFunc(r.Conditions, func(c ReattestCondition) bool { return c.State == state })
	}
	r.CouldNotTell = !is(stateNotMet) && is(stateUnknown)
	r.Would = !is(stateNotMet) && !is(stateUnknown)
}

// ReattestCheck says whether reattest would carry a gate over to the merge of
// source, without writing anything: no note is fetched or written, and no
// worktree is added. It picks and judges the note with the functions reattest
// uses, source standing in for the merge commit, which has its tree and, while
// the default branch does not move, its trusted base.
//
// What this clone cannot read is never a no: the answer is that it could not
// tell, with what to fetch. It cannot say how the steps that run again will end.
func (s *Service) ReattestCheck(ctx context.Context, source string, opts ReattestCheckOptions) (res ReattestCheckResult, err error) {
	res.Steps = []domain.StepName{}
	sha, err := s.repo.ResolveSHA(source)
	if err != nil {
		return res, fmt.Errorf("this clone does not hold %q (fetch it: git fetch %s %s): %w", source, s.remote, source, err)
	}
	res.Source = sha
	tree, err := s.repo.TreeSHA(sha)
	if err != nil {
		return res, fmt.Errorf("this clone cannot read %s (fetch it: git fetch %s %s): %w", shortSHA(sha), s.remote, sha, err)
	}
	trust, err := s.reattestSourceSet()
	if err != nil {
		return res, err
	}
	defer res.answer()

	src, from := s.checkSource(ctx, &res, sha, tree, trust)
	s.checkTree(&res, sha, tree, opts.Tree)
	if src == nil {
		res.add(condRerun, stateUnchecked, "there is no note to carry")
		return res, nil
	}
	s.checkRerun(ctx, &res, sha, from, src, opts.Runner)
	return res, nil
}

// checkSource adds the source note's condition and returns the note reattest
// would take and its commit; nil when there is none to judge.
func (s *Service) checkSource(ctx context.Context, res *ReattestCheckResult, head, tree string, trust domain.TrustAnchor) (src *domain.RunRecord, from string) {
	// reattest fetches the notes first; a check must not, so it asks whether
	// that would change what it reads.
	if s.repo.NotesBehind(ctx, s.remote) {
		res.add(condSource, stateUnknown, s.remote+" has notes this clone does not: git fetch "+s.remote+" "+git.NotesRef+":"+git.NotesRef)
		return nil, ""
	}
	if !trust.Judges() {
		res.add(condSource, stateNotMet, "no signing key and no trusted_keys in .warden.yaml: nothing identifies a validated commit")
		return nil, ""
	}
	from, src, err := s.treeEqualSource("", tree, trust)
	switch {
	case err != nil:
		res.add(condSource, stateUnknown, err.Error()+": git fetch "+s.remote+" "+git.NotesRef+":"+git.NotesRef)
		return nil, ""
	case from == "":
		if _, err := s.repo.ReadNote(head); err != nil {
			res.add(condSource, stateUnknown, "the note of "+shortSHA(head)+" cannot be read: "+err.Error()+": git fetch "+s.remote+" "+git.NotesRef+":"+git.NotesRef)
			return nil, ""
		}
		_, why := s.sourceNote(head, trust)
		res.add(condSource, stateNotMet, why)
		return nil, ""
	}
	res.Carries = from
	if src.Statement != nil {
		res.add(condSource, stateNotMet, refuseStatementSource(head, from).RecheckWhy...)
		return nil, ""
	}
	if from == head {
		res.add(condSource, stateMet)
	} else {
		res.add(condSource, stateMet, "reattest takes the note of "+shortSHA(from)+", which has the same tree, not that of "+shortSHA(head))
	}
	return src, from
}

// checkTree adds the condition that the merge has head's tree.
func (s *Service) checkTree(res *ReattestCheckResult, head, tree, asked string) {
	if asked == "" {
		res.add(condTree, stateUnchecked, "no --tree: whether the merge will have "+shortSHA(head)+"'s tree is not known")
		return
	}
	switch want, err := s.repo.NamedTree(asked); {
	case err != nil:
		res.add(condTree, stateUnknown, "this clone does not hold "+asked+": git fetch "+s.remote+" "+asked)
	case want == tree:
		res.add(condTree, stateMet)
	default:
		res.add(condTree, stateNotMet, "tree "+shortSHA(want)+" is not "+shortSHA(head)+"'s tree "+shortSHA(tree))
	}
}

// checkRerun adds the condition that the steps which do not travel can run
// again, as reattest decides it.
func (s *Service) checkRerun(ctx context.Context, res *ReattestCheckResult, head, from string, src *domain.RunRecord, declared string) {
	uncarried, why, signed := s.uncarriedSteps(head, from, src)
	if len(uncarried) == 0 {
		res.add(condRerun, stateMet)
		return
	}
	var obstacles, unread []string
	if !signed {
		obstacles = append(obstacles, why[len(why)-1])
		why = why[:len(why)-1]
	}
	runner := declared
	if expect := s.expectedRunner(src.Root(), declared); expect != "" {
		runner = expect
		dir, remove, err := s.repo.ScratchCheckout(head)
		if err != nil {
			unread = append(unread, "no checkout to ask the runner setting in: "+err.Error()+
				": git archive "+shortSHA(head)+" >"+os.DevNull+" (a partial clone's files)")
		} else {
			here, err := s.runner.RunnerIdentity.Identity(ctx, dir)
			remove()
			switch {
			case err != nil:
				obstacles = append(obstacles, application.AskedRunner(err).Error())
			case here != expect:
				obstacles = append(obstacles, application.OtherRunner(here, expect).Error())
			}
		}
	}
	plan, planned := s.planRecheck(head, from, src.Root(), runner)
	if len(plan.toFetch) > 0 {
		unread = append(unread, strings.Join(planned, "; ")+": "+strings.Join(slices.Compact(plan.toFetch), "; "))
	} else {
		obstacles = append(obstacles, planned...)
	}
	switch {
	case len(obstacles) > 0:
		res.add(condRerun, stateNotMet, append(why, obstacles...)...)
	case len(unread) > 0:
		res.add(condRerun, stateUnknown, unread...)
	default:
		res.Steps = plan.steps
		res.add(condRerun, stateMet)
	}
}
