package application

import (
	"context"
	"slices"
	"strings"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/policy"
)

// Toolchain observes what a tree scope fingerprints besides the policy: the
// executables steps start, and the platform (ADR 0010 §4). The runner probes
// it when it records a scope; verify probes it again on its own machine.
type Toolchain interface {
	// Probe resolves each name on PATH and digests the file it names. A name
	// that does not resolve comes back with an empty path and digest.
	Probe(names []string) []domain.ToolProbe
	// Platform is GOOS/GOARCH of this warden.
	Platform() string
	// OperatorConfig is the digest of the operator's configuration outside
	// the tree that can change what a step checks (ADR 0013 §2). An error
	// leaves no fingerprint: one is never computed from a guess.
	OperatorConfig() (string, error)
}

// ReuseJudge decides what keeps a proof from being reused, with the commit's
// reuse declarations judged against its trusted base (#440). The runner asks
// it so the run's notice says what verify will say; verify asks the same code.
type ReuseJudge interface {
	// ReuseObstacles names what keeps a proof of resolved, recorded for sha
	// gated for branch, from being reused. Empty means nothing does.
	ReuseObstacles(resolved domain.ResolvedPolicy, sha, branch string) []string
}

// EffectivePolicy resolves cfg for one invocation exactly as a gate run does:
// the rules matched against branch and the diff's paths and risk, with the
// configured commands attached. The prover's fingerprint and verify's
// recomputation both come from here, so the two cannot drift apart.
func EffectivePolicy(cfg domain.Config, hook domain.Hook, branch string, diff domain.DiffStats) domain.ResolvedPolicy {
	risk := cfg.Risk.Thresholds().Classify(diff)
	resolved := policy.Resolve(cfg, policy.Input{Hook: hook, Branch: branch, Paths: diff.Paths, Risk: risk})
	resolved.Commands = cfg.Commands
	resolved.AgentCommands = cfg.AgentCommands
	return resolved
}

// shell is what runs every configured command (sh -c), so it is part of the
// toolchain whenever any step has a command.
const shell = "sh"

// ComputeFingerprint is the fingerprint of a run under resolved, on the
// machine tc probes. Tools are the executables the steps' commands start,
// plus the shell, sorted by name.
func ComputeFingerprint(resolved domain.ResolvedPolicy, version, runner string, tc Toolchain) (domain.Fingerprint, error) {
	digest, err := domain.PolicyDigest(resolved)
	if err != nil {
		return domain.Fingerprint{}, err
	}
	var names []string
	for _, s := range resolved.Steps {
		cmd := resolved.Commands[string(s)]
		if strings.TrimSpace(cmd) == "" {
			continue
		}
		names = append(names, shell)
		names = append(names, domain.CommandExecutables(cmd)...)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	operator, err := tc.OperatorConfig()
	if err != nil {
		return domain.Fingerprint{}, err
	}
	tools := tc.Probe(names)
	slices.SortFunc(tools, func(a, b domain.ToolProbe) int { return strings.Compare(a.Name, b.Name) })
	return domain.Fingerprint{
		WardenVersion: version,
		Policy:        digest,
		Tools:         tools,
		Platform:      tc.Platform(),
		Runner:        runner,
		// OperatorConfig is what tree scope version 2 adds (ADR 0013 §2).
		OperatorConfig: operator,
	}, nil
}

// attachTreeScope records and signs the run's tree scope when the caller
// asked for the tree proof key (ADR 0010), or the user's runner setting did,
// which is what was asked before the steps in the worktree dir. It returns a notice for the run's
// output: why no scope was written, or why the one written is not reusable.
// It never changes the verdict or the record's own signature: a scope that
// cannot be written costs reuse, never the proof.
func (r *Runner) attachTreeScope(ctx context.Context, record *domain.RunRecord, resolved domain.ResolvedPolicy, sha, branch string, asked runnerSetting, dir string) (notice string) {
	runner, why, wanted := r.scopeRunner(ctx, asked, dir)
	if !wanted {
		return ""
	}
	const prefix = "tree-scoped proof not recorded: "
	switch {
	case why != "":
		return prefix + why
	case !record.Signed() || r.Signer == nil:
		return prefix + "the record is unsigned, and an unsigned scope proves nothing"
	case r.Signer.Algorithm() != domain.AlgorithmEd25519:
		return prefix + "an SSH signer can need a touch or a confirmation for every signature, so warden asked it once, for the record; tree reuse needs warden's own key"
	case !record.FullScope():
		return prefix + "this run checked only the affected workspaces"
	case r.Toolchain == nil:
		return prefix + "this warden cannot observe the toolchain"
	case strings.TrimSpace(runner) == "":
		// The runner identity is the only cover for what the tool probe cannot
		// see (ADR 0010 §4); an empty one would match any other empty one.
		return prefix + "no runner identity (--runner) was given"
	}
	tree, err := r.Git.CommitTree(sha)
	if err != nil || tree == "" {
		return prefix + "cannot read the tree of " + sha
	}
	fp, err := ComputeFingerprint(resolved, r.Settings.Version, runner, r.Toolchain)
	if err != nil {
		return prefix + err.Error()
	}
	record.TreeScope = &domain.TreeScope{
		Version:      domain.TreeScopeVersion,
		Tree:         tree,
		Fingerprint:  fp,
		CommitScoped: domain.CommitScopedSteps(resolved),
	}
	payload, err := record.TreeScopeSigningPayload()
	if err == nil {
		record.TreeScope.Signature, err = r.Signer.Sign(payload)
	}
	if err != nil {
		record.TreeScope = nil
		return prefix + "signing the scope failed: " + err.Error() + " (the record's signature is unaffected)"
	}
	if obstacles := r.reuseObstacles(resolved, sha, branch); len(obstacles) > 0 {
		return "tree-scoped proof recorded but not reusable: " + strings.Join(obstacles, "; ")
	}
	return ""
}

// reuseObstacles is the ReuseJudge's verdict, or, without one, the
// commit-scoped steps with no tree_safe declaration honored: this run cannot
// see the trusted base, and saying "reusable" on the strength of the commit's
// own declarations is the over-claim #440 removed from verify.
func (r *Runner) reuseObstacles(resolved domain.ResolvedPolicy, sha, branch string) []string {
	if r.Reuse != nil {
		return r.Reuse.ReuseObstacles(resolved, sha, branch)
	}
	strict := resolved
	strict.TreeSafeSteps = nil
	return domain.TreeReuseObstacles(strict)
}
