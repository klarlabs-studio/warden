package service

import (
	"slices"
	"strings"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/policy"
)

// notRecheckedWhy names the verdicts rec, the note on target, carries without
// their having been reached for target (ADR 0011): the commit-scoped steps of
// the run a re-attestation relocated. Empty means rec carries nothing it
// should not, which is always the case for a note that is not a
// re-attestation.
//
// It does not take the note's own NotRechecked list at its word. A
// re-attestation needs no trust from whoever wrote it, so a note that simply
// omits the list (any note an older warden writes, for one) would otherwise
// pass. The list is recomputed from what the carried run signed (its steps and
// agents) and the configuration committed at target, whose tree is the
// carried run's tree, its tree_safe declarations honored only where the
// trusted base makes them too (#440). The note's own list is added to that,
// never subtracted from it.
//
// Fails closed: if the configuration cannot be read, no step's verdict can be
// shown to depend only on the tree, so every step the run recorded is named.
//
// anchor is what the declarations are judged against: a range gate passes
// its own trusted BASE; nil means the remote's default branch.
//
// why says, for each tree_safe declaration the trusted bases did not vouch
// for, the base that refused it and why, or why none could be judged, so a
// refusal does not leave a reader with a tree_safe line in front of them
// guessing.
func (s *Service) notRecheckedWhy(target string, rec *domain.RunRecord, anchor *declAnchor) (steps []domain.StepName, why []string) {
	if rec == nil {
		return nil, nil
	}
	if rec.ReattestedFrom == "" && rec.CarriedOriginal == nil {
		return slices.Clone(rec.NotRechecked), nil
	}
	steps, why = s.commitScopedOfRun(target, rec, anchor)
	return mergeSteps(steps, rec.NotRechecked), why
}

// commitScopedOfRun is the commit-scoped steps of the run rec carries (its
// root), as classified under the configuration committed at commit, with its
// reuse declarations limited to what the trusted bases vouch for (#440): the
// base of commit AND of the source the run was made for. A change cannot
// declare its own history-reading step tree_safe and have its verdict
// carried, whether by a squash (commit's base is the branch before it) or a
// rebase-merge (commit's parent carries the declaration; the source's fork
// point does not). Only narrowing comes from the note: an extra source can
// add a base, never remove one. An unreadable configuration, at commit or at
// a base, classifies every step as commit-scoped.
func (s *Service) commitScopedOfRun(commit string, rec *domain.RunRecord, anchor *declAnchor) (steps []domain.StepName, why []string) {
	orig := rec.Root()
	cfg, _, err := s.configurationAt(commit)
	if err != nil {
		return slices.Clone(orig.StepsRun), []string{"the configuration at " + shortSHA(commit) + " cannot be read: " + err.Error()}
	}
	var a declAnchor
	if anchor != nil {
		a = *anchor
	} else if a, err = s.defaultAnchor(); err != nil {
		return slices.Clone(orig.StepsRun), []string{"cannot find the trusted base: " + err.Error()}
	}
	bases, err := s.trustedBases(a, commit, orig.CommitSHA, rec.ReattestedFrom)
	if err != nil {
		return slices.Clone(orig.StepsRun), []string{err.Error()}
	}
	resolved := policy.ForRecord(cfg, orig.StepsRun, orig.Agent)
	return domain.CommitScopedSteps(withBases(resolved, bases)), unhonored(resolved, bases)
}

// mergeSteps is a followed by the entries of b it does not already hold.
func mergeSteps(a, b []domain.StepName) []domain.StepName {
	out := slices.Clone(a)
	for _, s := range b {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// withoutSteps is steps minus drop, order kept.
func withoutSteps(steps, drop []domain.StepName) []domain.StepName {
	out := make([]domain.StepName, 0, len(steps))
	for _, s := range steps {
		if !slices.Contains(drop, s) {
			out = append(out, s)
		}
	}
	return out
}

// NotRecheckedReason is the one-line refusal for a re-attestation that
// carries commit-scoped verdicts, with the fix. Shared by every surface that
// reports one, so the reason and the remedy read the same everywhere.
//
// why, when given, says why steps the configuration declares tree_safe are
// among them (see notRecheckedWhy).
func NotRecheckedReason(sha string, steps []domain.StepName, why ...string) string {
	names := make([]string, len(steps))
	for i, st := range steps {
		names[i] = string(st)
	}
	because := ""
	if len(why) > 0 {
		because = " [" + strings.Join(why, "; ") + "]"
	}
	return "the gate's commit-scoped steps (" + strings.Join(names, ", ") + ")" + because + " were never run on " +
		shortSHA(sha) + ", and a re-attestation carries only tree-scoped verdicts; " +
		"run the gate on this commit (e.g. `warden run pre-push --attest-only` with it checked out)"
}
