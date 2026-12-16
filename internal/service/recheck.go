package service

import (
	"slices"
	"strings"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/policy"
)

// notRechecked names the verdicts rec, the note on target, carries without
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
func (s *Service) notRechecked(target string, rec *domain.RunRecord) []domain.StepName {
	if rec == nil {
		return nil
	}
	if rec.ReattestedFrom == "" && rec.CarriedOriginal == nil {
		return slices.Clone(rec.NotRechecked)
	}
	return mergeSteps(s.commitScopedOfRun(target, rec.Root()), rec.NotRechecked)
}

// commitScopedOfRun is the commit-scoped steps of the run orig records, as
// classified under the configuration committed at commit, with its reuse
// declarations limited to what commit's trusted base vouches for (#440): a
// change cannot declare its own history-reading step tree_safe and have its
// verdict carried. An unreadable configuration, at commit or at the base,
// classifies every step as commit-scoped.
func (s *Service) commitScopedOfRun(commit string, orig *domain.RunRecord) []domain.StepName {
	cfg, _, err := s.configurationAt(commit)
	if err != nil {
		return slices.Clone(orig.StepsRun)
	}
	base, err := s.trustedDeclarations(commit, "")
	if err != nil {
		return slices.Clone(orig.StepsRun)
	}
	resolved := policy.ForRecord(cfg, orig.StepsRun, orig.Agent)
	return domain.CommitScopedSteps(policy.WithTrustedDeclarations(resolved, base))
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
func NotRecheckedReason(sha string, steps []domain.StepName) string {
	names := make([]string, len(steps))
	for i, st := range steps {
		names[i] = string(st)
	}
	return "the gate's commit-scoped steps (" + strings.Join(names, ", ") + ") were never run on " +
		shortSHA(sha) + ", and a re-attestation carries only tree-scoped verdicts; " +
		"run the gate on this commit (e.g. `warden run pre-push --attest-only` with it checked out)"
}
