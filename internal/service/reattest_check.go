package service

import (
	"context"
	"fmt"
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
	condSetup  = "setup"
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

// The exit codes of a check; 2 is a usage error, which makes no result.
const (
	exitYes     = 0
	exitNo      = 1
	exitUnknown = 3
)

// ExitCode is the answer, read off the conditions. A condition not met is a
// refusal reattest itself would give on facts that were read, and is a no
// whatever else is unknown. Everything that could not be set up, asked or read
// is "could not tell".
func (r ReattestCheckResult) ExitCode() int {
	is := func(state string) bool {
		return slices.ContainsFunc(r.Conditions, func(c ReattestCondition) bool { return c.State == state })
	}
	switch {
	case is(stateNotMet):
		return exitNo
	case is(stateUnknown):
		return exitUnknown
	}
	return exitYes
}

func (r *ReattestCheckResult) answer() {
	r.Would = r.ExitCode() == exitYes
	r.CouldNotTell = r.ExitCode() == exitUnknown
}

// ReattestCouldNotTell is the result of a check of source that could not be
// made at all.
func ReattestCouldNotTell(source string, err error) ReattestCheckResult {
	res := ReattestCheckResult{Source: source, Steps: []domain.StepName{}}
	res.add(condSetup, stateUnknown, err.Error())
	res.answer()
	return res
}

// ReattestCheck says whether reattest would carry a gate over to the merge of
// source, without writing anything: no note is fetched or written, and no
// worktree is added. It picks and judges the note with the functions reattest
// uses, source standing in for the merge commit, which has its tree and, while
// the default branch does not move, its trusted base. It cannot say how the
// steps that run again will end.
func (s *Service) ReattestCheck(ctx context.Context, source string, opts ReattestCheckOptions) ReattestCheckResult {
	sha, err := s.repo.ResolveSHA(source)
	if err != nil {
		return ReattestCouldNotTell(source, fmt.Errorf("this clone does not hold %q: %w", source, err))
	}
	tree, err := s.repo.TreeSHA(sha)
	if err != nil {
		// rev-parse takes any full id, held or not.
		return ReattestCouldNotTell(sha, fmt.Errorf("this clone does not hold %s, or cannot read it: %w", shortSHA(sha), err))
	}
	trust, err := s.reattestSourceSet()
	if err != nil {
		return ReattestCouldNotTell(sha, err)
	}
	res := ReattestCheckResult{Source: sha, Steps: []domain.StepName{}}
	src, from := s.checkSource(ctx, &res, sha, tree, trust)
	s.checkTree(&res, sha, tree, opts.Tree)
	if src == nil {
		res.add(condRerun, stateUnchecked, "there is no note to carry")
	} else {
		s.checkRerun(ctx, &res, sha, from, src, opts.Runner)
	}
	res.answer()
	return res
}

// checkSource adds the source note's condition and returns the note reattest
// would take and its commit; nil when there is none to judge.
func (s *Service) checkSource(ctx context.Context, res *ReattestCheckResult, head, tree string, trust domain.TrustAnchor) (src *domain.RunRecord, from string) {
	// reattest fetches the notes first; a check must not, so it asks whether
	// that would change what it reads.
	switch notes, err := s.repo.RemoteNotes(ctx, s.remote); {
	case err != nil:
		res.add(condSource, stateUnknown, s.remote+" cannot be asked whether it has newer notes: "+err.Error())
		return nil, ""
	case notes == git.NotesBehind:
		res.add(condSource, stateUnknown, s.remote+" has notes this clone does not ("+git.NotesRef+")")
		return nil, ""
	case notes == git.NotesDiverged:
		// reattest's fetch is refused then, and it judges this clone's.
		defer func() {
			c := &res.Conditions[len(res.Conditions)-1]
			line := s.remote + " has other notes than this clone; reattest keeps this clone's"
			if c.Why != "" {
				line = c.Why + "; " + line
			}
			c.Why = line
		}()
	}
	if !trust.Judges() {
		res.add(condSource, stateNotMet, "no signing key and no trusted_keys in .warden.yaml: nothing identifies a validated commit")
		return nil, ""
	}
	from, src, err := s.treeEqualSource("", tree, trust)
	switch {
	case err != nil:
		res.add(condSource, stateUnknown, "the notes cannot be listed: "+err.Error())
		return nil, ""
	case from == "":
		if _, err := s.repo.ReadNote(head); err != nil {
			res.add(condSource, stateUnknown, "the note of "+shortSHA(head)+" cannot be read: "+err.Error())
			return nil, ""
		}
		if signed := s.retiredSigned(tree, trust); signed != "" && s.repo.IsShallow() {
			res.add(condSource, stateUnknown, "a retired key signed the note of "+shortSHA(signed)+
				", and this shallow clone lacks the history that says whether it was signed in time")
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

// retiredSigned is a noted commit with this tree whose note a retired key
// signed, or "".
func (s *Service) retiredSigned(tree string, trust domain.TrustAnchor) string {
	var retired []string
	for _, k := range trust.Retired {
		retired = append(retired, k.Key)
	}
	noted, err := s.repo.NotedCommits()
	if err != nil || len(retired) == 0 {
		return ""
	}
	for _, c := range noted {
		if t, err := s.repo.TreeSHA(c); err != nil || t != tree {
			continue
		}
		if rec, err := s.repo.ReadNote(c); err == nil && rec != nil && rec.SignedValidlyByAny(retired) {
			return c
		}
	}
	return ""
}

// checkTree adds the condition that the merge has head's tree.
func (s *Service) checkTree(res *ReattestCheckResult, head, tree, asked string) {
	if asked == "" {
		res.add(condTree, stateUnchecked, "no --tree: whether the merge will have "+shortSHA(head)+"'s tree is not known")
		return
	}
	switch want, err := s.repo.NamedTree(asked); {
	case err != nil:
		res.add(condTree, stateUnknown, "this clone does not hold "+asked)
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
	var refusals, unread []string
	runner := declared
	if expect := s.expectedRunner(src.Root(), declared); expect != "" {
		runner = expect
		switch here, err := s.runnerAt(ctx, head); {
		case err != nil:
			unread = append(unread, application.AskedRunner(err).Error())
		case here != expect:
			refusals = append(refusals, application.OtherRunner(here, expect).Error())
		}
	}
	plan, planned := s.planRecheck(head, from, src.Root(), runner)
	for _, reason := range planned {
		if slices.Contains(plan.unread, reason) {
			unread = append(unread, reason)
		} else {
			refusals = append(refusals, reason)
		}
	}
	if !signed {
		// That there is anything to sign for rests on head's configuration.
		if _, _, err := s.configurationAt(head); err == nil {
			refusals = append(refusals, why[len(why)-1])
		}
		why = why[:len(why)-1]
	}
	switch {
	case len(refusals) > 0:
		res.add(condRerun, stateNotMet, append(why, refusals...)...)
	case len(unread) > 0:
		res.add(condRerun, stateUnknown, unread...)
	default:
		res.Steps = plan.steps
		res.add(condRerun, stateMet)
	}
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
