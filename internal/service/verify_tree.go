package service

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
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
	// Exclude names commits whose proofs the caller has already ruled out,
	// for reasons warden cannot see (kiln#216: a note that never reached the
	// remote, so nobody else could check the reuse). Each is resolved like
	// --commit. An excluded candidate is skipped and reported as the
	// caller's exclusion, so the next tree-identical candidate gets its turn.
	// Exclusion only narrows reuse: it never makes a candidate eligible, and
	// it does not touch the commit's own note.
	Exclude []string
}

// excludedByCaller is the refusal an excluded candidate is reported with.
const excludedByCaller = "excluded by the caller"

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
	excluded, err := s.resolveAll(opts.Exclude)
	if err != nil {
		return res, err
	}
	candidates, err := s.treeEqualNoted(res.SHA, tree)
	if err != nil || len(candidates) == 0 {
		return res, err
	}
	want, resolved, err := s.treeFingerprint(res.SHA, opts.Branch, opts.Runner)
	if err != nil {
		res.TreeRefusal = "cannot compute this commit's fingerprint: " + err.Error()
		return res, nil
	}
	anchor, err := s.defaultAnchor()
	if err != nil {
		res.TreeRefusal = "cannot find the trusted base: " + err.Error()
		return res, nil
	}
	for _, p := range candidates {
		if excluded[p] {
			res.TreeCandidates = append(res.TreeCandidates, TreeCandidate{Commit: p, Refusals: []string{excludedByCaller}})
			continue
		}
		rec, err := s.repo.ReadNote(p)
		if err != nil || rec == nil {
			res.TreeCandidates = append(res.TreeCandidates, TreeCandidate{Commit: p, Refusals: []string{"the note cannot be read"}})
			continue
		}
		// The reuse declarations are judged against the trusted bases of both
		// C and P (#440): after a rebase-merge, C's own parent can carry the
		// declaration P's series introduced.
		obstacles := s.reuseObstacles(resolved, anchor, res.SHA, p)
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

// resolveAll resolves each commit-ish to its full commit id. One that does
// not resolve is an error: an exclusion that silently matched nothing would
// lend the very proof the caller ruled out.
func (s *Service) resolveAll(commitish []string) (map[string]bool, error) {
	out := make(map[string]bool, len(commitish))
	for _, c := range commitish {
		// ResolveSHA reads "" as HEAD and passes an option through to git.
		if c = strings.TrimSpace(c); c == "" || strings.HasPrefix(c, "-") {
			return nil, fmt.Errorf("excluded commit %q is not a commit", c)
		}
		sha, err := s.repo.ResolveSHA(c + "^{commit}")
		if err != nil {
			return nil, fmt.Errorf("cannot resolve excluded commit %q: %w", c, err)
		}
		out[sha] = true
	}
	return out, nil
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
// would record on this machine, and the policy it is computed from. The
// policy is resolved from the configuration committed at commit, with the
// diff and risk the gate computes against <remote>/<branch>
// (Runner.diffForRisk), so it is what the commit's effective policy would be,
// not what any note says it was. Which of its steps block reuse is decided
// separately (reuseObstacles), against the trusted bases.
func (s *Service) treeFingerprint(commit, branch, runner string) (domain.Fingerprint, domain.ResolvedPolicy, error) {
	if s.toolchain == nil {
		return domain.Fingerprint{}, domain.ResolvedPolicy{}, errors.New("this warden cannot observe the toolchain")
	}
	cfg, _, err := s.configurationAt(commit)
	if err != nil {
		return domain.Fingerprint{}, domain.ResolvedPolicy{}, fmt.Errorf("configuration at %s: %w", shortSHA(commit), err)
	}
	diff, err := s.pushDiff(commit, branch, cfg.PR.Base)
	if err != nil {
		return domain.Fingerprint{}, domain.ResolvedPolicy{}, err
	}
	resolved := application.EffectivePolicy(cfg, domain.PrePush, branch, diff)
	fp, err := application.ComputeFingerprint(resolved, s.version, runner, s.toolchain)
	if err != nil {
		return domain.Fingerprint{}, domain.ResolvedPolicy{}, err
	}
	return fp, resolved, nil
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
