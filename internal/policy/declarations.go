package policy

import (
	"maps"
	"slices"

	"go.klarlabs.de/warden/internal/domain"
)

// WithTrustedDeclarations is p with its reuse declarations limited to what
// base, the configuration of the trusted base, vouches for (#440). p is a
// policy resolved from a commit's own configuration, with its commands set.
//
// `tree_safe:` widens reuse, so the commit under test must not be able to
// grant it to itself: a step stays tree-safe only if base lists it too, for
// the same command. A declaration is an assertion about a command; carried
// over to a command the change put in its place, it would vouch for code
// nobody asserted anything about.
//
// `commit_scoped:` narrows reuse, so both lists count: the commit may add
// entries, and it cannot remove one base made.
//
// The fingerprint is computed from p as it was: it must equal what the
// prover recorded from the same configuration. This view is for deciding
// which steps are commit-scoped, and nothing else.
func WithTrustedDeclarations(p domain.ResolvedPolicy, base domain.Config) domain.ResolvedPolicy {
	out := p
	out.CommitScopedSteps = maps.Clone(p.CommitScopedSteps)
	if out.CommitScopedSteps == nil {
		out.CommitScopedSteps = map[domain.StepName]bool{}
	}
	for _, s := range base.CommitScoped {
		out.CommitScopedSteps[domain.StepName(s)] = true
	}
	out.TreeSafeSteps = map[domain.StepName]bool{}
	for s := range p.TreeSafeSteps {
		if slices.Contains(base.TreeSafe, string(s)) && base.Commands[string(s)] == p.Commands[string(s)] {
			out.TreeSafeSteps[s] = true
		}
	}
	return out
}
