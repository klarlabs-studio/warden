package service

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/policy"
)

// TreeProofOptions are the caller's trusted inputs to a tree-keyed verify
// (ADR 0010 §6). They come from the caller, never from the commit under test.
type TreeProofOptions struct {
	// Branch is the branch the commit is gated for. It decides which rules
	// the commit's effective policy matches, so it is required.
	Branch string
	// Runner is the runner identity the caller declares; it must equal the
	// one the proof recorded.
	Runner string
}

// TreeCandidate is a tree-identical, noted commit that a tree-keyed verify
// considered and refused, with every reason it was refused.
type TreeCandidate struct {
	Commit   string
	Refusals []string
}

// VerifyTreeKeyed verifies a commit under the tree proof key: it accepts the
// commit's own note as Verify does and, failing that, a trusted, signed,
// full-scope proof made for another commit with the same tree, when that
// proof's fingerprint equals the one this machine computes for the commit and
// no step in the gate is commit-scoped (ADR 0010). It is read-only.
//
// The tree key is something only a caller asks for: VerifyWithPolicy, and so
// every existing caller, never reuses a proof across commits.
func (s *Service) VerifyTreeKeyed(commitish string, opts TreeProofOptions, trustedKeys ...string) (VerifyResult, error) {
	if strings.TrimSpace(opts.Branch) == "" {
		return VerifyResult{}, errors.New("the tree proof key needs --branch: the branch a commit is gated for decides its effective policy")
	}
	if strings.TrimSpace(opts.Runner) == "" {
		return VerifyResult{}, errors.New("the tree proof key needs --runner: the runner identity covers what the tool probe cannot see")
	}
	res, err := s.VerifyWithPolicy(commitish, ExternalReject, trustedKeys...)
	if err != nil {
		return res, err
	}
	if res.Validated {
		res.ProofKey, res.ProvenCommit = domain.ProofKeyCommit, res.SHA
		return res, nil
	}
	switch {
	case len(trustedKeys) == 0:
		res.TreeRefusal = "tree reuse needs a pinned signer (--key): an unpinned proof could come from anyone, a fork's run included"
		return res, nil
	case res.Signed && !res.SignatureValid:
		res.TreeRefusal = "the commit's own note carries a signature that does not verify"
		return res, nil
	}
	tree, err := s.repo.TreeSHA(res.SHA)
	if err != nil {
		return res, fmt.Errorf("tree of %s: %w", res.SHA, err)
	}
	candidates, err := s.treeEqualNoted(res.SHA, tree)
	if err != nil || len(candidates) == 0 {
		return res, err
	}
	want, obstacles, err := s.treeFingerprint(res.SHA, opts.Branch, opts.Runner)
	if err != nil {
		res.TreeRefusal = "cannot compute this commit's fingerprint: " + err.Error()
		return res, nil
	}
	for _, p := range candidates {
		rec, err := s.repo.ReadNote(p)
		if err != nil || rec == nil {
			res.TreeCandidates = append(res.TreeCandidates, TreeCandidate{Commit: p, Refusals: []string{"the note cannot be read"}})
			continue
		}
		refusals := treeRefusals(rec, p, tree, want, obstacles, trustedKeys)
		if len(refusals) > 0 {
			res.TreeCandidates = append(res.TreeCandidates, TreeCandidate{Commit: p, Refusals: refusals})
			continue
		}
		res.Validated, res.Trusted = true, true
		res.Record = rec
		res.Signed, res.SignatureValid, res.Signer = true, true, rec.SignerFingerprint()
		res.CarriedTrust, res.External, res.ExternalRefused, res.Affected, res.ScopeRefused = false, false, false, false, false
		res.NotRechecked, res.RecheckRefused = nil, false
		res.ProofKey, res.ProvenCommit = domain.ProofKeyTree, p
		return res, nil
	}
	return res, nil
}

// treeEqualNoted lists the noted commits other than target whose tree is
// tree, in the order git lists notes.
func (s *Service) treeEqualNoted(target, tree string) ([]string, error) {
	noted, err := s.repo.NotedCommits()
	if err != nil {
		return nil, nil // no notes ref: nothing has been proven here
	}
	trees, err := s.repo.TreesOf(noted)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range noted {
		if c != target && trees[c] == tree {
			out = append(out, c)
		}
	}
	return out, nil
}

// treeRefusals names every reason rec, the note on candidate p, may not stand
// for a commit with tree cTree and fingerprint want. Empty means accept.
func treeRefusals(rec *domain.RunRecord, p, cTree string, want domain.Fingerprint, obstacles, trustedKeys []string) []string {
	var out []string
	add := func(reason string) {
		if !slices.Contains(out, reason) {
			out = append(out, reason)
		}
	}
	if defect := rec.AttestDefect(p); defect != "" {
		add("the note does not attest " + shortSHA(p) + ": " + defect)
	}
	if !rec.VerifySignature() {
		add("the record's signature does not verify")
	} else if !keyTrusted(rec, trustedKeys) {
		add("not signed by a pinned key (signer " + rec.SignerFingerprint() + ")")
	}
	if rec.IsExternal() {
		add("an external-run attestation: warden did not run the checks")
	}
	if !rec.FullScope() {
		add("not full-scope: the run checked only the affected workspaces")
	}
	if rec.ReattestedFrom != "" || rec.CarriedOriginal != nil {
		add("a re-attestation, not a run")
	}
	scope := rec.TreeScope
	if scope == nil {
		add("no tree scope: the proof was made without --proof-key tree")
		return out
	}
	if scope.Version != domain.TreeScopeVersion {
		add(fmt.Sprintf("tree scope version %d is not one this warden reads", scope.Version))
		return out
	}
	if !rec.TreeScopeSigned() {
		add("the tree scope signature does not verify")
	}
	if scope.Tree != cTree {
		add("the scope names tree " + shortSHA(scope.Tree) + ", the commit has " + shortSHA(cTree))
	}
	if len(scope.CommitScoped) > 0 {
		names := make([]string, len(scope.CommitScoped))
		for i, st := range scope.CommitScoped {
			names[i] = string(st)
		}
		add("commit-scoped steps: " + strings.Join(names, ", "))
	}
	for _, o := range obstacles {
		add(o)
	}
	if mm := scope.Fingerprint.Mismatches(want); len(mm) > 0 {
		add("fingerprint differs: " + strings.Join(mm, ", "))
	}
	return out
}

// treeFingerprint is the fingerprint a pre-push gate of commit for branch
// would record on this machine, and what would keep its proof from being
// reusable. The policy is resolved from the configuration committed at
// commit, with the diff and risk the gate computes against <remote>/<branch>
// (Runner.diffForRisk), so it is what the commit's effective policy would be,
// not what any note says it was. The obstacles judge the commit's reuse
// declarations against the trusted base (trustedDeclarations); a base whose
// configuration cannot be read is itself an obstacle.
func (s *Service) treeFingerprint(commit, branch, runner string) (domain.Fingerprint, []string, error) {
	if s.toolchain == nil {
		return domain.Fingerprint{}, nil, errors.New("this warden cannot observe the toolchain")
	}
	cfg, _, err := s.configurationAt(commit)
	if err != nil {
		return domain.Fingerprint{}, nil, fmt.Errorf("configuration at %s: %w", shortSHA(commit), err)
	}
	diff, err := s.pushDiff(commit, branch, cfg.PR.Base)
	if err != nil {
		return domain.Fingerprint{}, nil, err
	}
	resolved := application.EffectivePolicy(cfg, domain.PrePush, branch, diff)
	fp, err := application.ComputeFingerprint(resolved, s.version, runner, s.toolchain)
	if err != nil {
		return domain.Fingerprint{}, nil, err
	}
	// Which steps are commit-scoped is decided with the declarations the
	// trusted base vouches for, never the commit's own alone (#440): a change
	// could otherwise declare its own history-reading step tree_safe.
	base, err := s.trustedDeclarations(commit, branch)
	if err != nil {
		return fp, []string{err.Error()}, nil
	}
	return fp, domain.TreeReuseObstacles(policy.WithTrustedDeclarations(resolved, base)), nil
}

// pushDiff is the diff a pre-push gate of commit on branch measures, with the
// same base fallbacks as Runner.diffForRisk and Runner.firstPushBase.
func (s *Service) pushDiff(commit, branch, prBase string) (domain.DiffStats, error) {
	base, err := s.repo.MergeBaseOf(commit, s.remote+"/"+branch)
	if err != nil || base == "" {
		base, err = s.firstPushBaseOf(commit, prBase)
		if err != nil {
			return domain.DiffStats{}, err
		}
	}
	return s.repo.DiffStatsBetween(base, commit)
}

func (s *Service) firstPushBaseOf(commit, prBase string) (string, error) {
	if prBase = strings.TrimSpace(prBase); prBase != "" {
		if base, err := s.repo.MergeBaseOf(commit, s.remote+"/"+prBase); err == nil && base != "" {
			return base, nil
		}
	}
	if ref, err := s.repo.DefaultBranchRef(s.remote); err == nil {
		if ref = strings.TrimSpace(ref); ref != "" {
			if base, err := s.repo.MergeBaseOf(commit, ref); err == nil && base != "" {
				return base, nil
			}
		}
	}
	return s.repo.EmptyTree()
}
