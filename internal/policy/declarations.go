package policy

import (
	"maps"
	"slices"

	"go.klarlabs.de/warden/internal/domain"
)

// WithTrustedDeclarations is p with its reuse declarations limited to what
// every one of bases, the configurations of the trusted bases, vouches for
// (#440). p is a policy resolved from a commit's own configuration, with its
// commands set. More bases can only narrow: a step is tree-safe only if all
// of them declare it, and every one's commit_scoped entries count. No bases
// at all leaves no step tree-safe.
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
func WithTrustedDeclarations(p domain.ResolvedPolicy, bases ...domain.Config) domain.ResolvedPolicy {
	out := p
	out.CommitScopedSteps = maps.Clone(p.CommitScopedSteps)
	if out.CommitScopedSteps == nil {
		out.CommitScopedSteps = map[domain.StepName]bool{}
	}
	for i := range bases {
		for _, s := range bases[i].CommitScoped {
			out.CommitScopedSteps[domain.StepName(s)] = true
		}
	}
	out.TreeSafeSteps = map[domain.StepName]bool{}
	if len(bases) == 0 {
		return out
	}
	for s := range p.TreeSafeSteps {
		if allDeclare(bases, s, p.Commands[string(s)]) {
			out.TreeSafeSteps[s] = true
		}
	}
	return out
}

// allDeclare reports whether every one of bases declares s tree-safe for command.
func allDeclare(bases []domain.Config, s domain.StepName, command string) bool {
	for i := range bases {
		if !DeclaresTreeSafe(&bases[i], s, command) {
			return false
		}
	}
	return true
}

// DeclaresTreeSafe reports whether cfg declares step s tree-safe for command.
func DeclaresTreeSafe(cfg *domain.Config, s domain.StepName, command string) bool {
	return slices.Contains(cfg.TreeSafe, string(s)) && cfg.Commands[string(s)] == command
}
