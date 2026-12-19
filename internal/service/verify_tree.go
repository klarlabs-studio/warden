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
	// NoteObject, when set, is the one note object the proof may come from
	// (kiln#239): it is read from the object store, the commit it names is
	// the only candidate, and no notes ref is read, the commit's own note
	// included.
	NoteObject string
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
	res, pin, err := s.treeStart(commitish, opts.NoteObject, trustedKeys)
	if err != nil || res.Validated || res.TreeRefusal != "" {
		return res, err
	}
	tree, err := s.repo.TreeSHA(res.SHA)
	if err != nil {
		return res, fmt.Errorf("tree of %s: %w", res.SHA, err)
	}
	excluded, err := s.resolveExcluded(opts.Exclude)
	if err != nil {
		return res, err
	}
	var candidates []string
	if pin != nil {
		candidates, res.TreeCandidates = pin.candidates(s, res.SHA, tree)
	} else if candidates, err = s.treeEqualNoted(res.SHA, tree); err != nil {
		return res, err
	}
	if len(candidates) == 0 {
		return res, nil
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
		rec, err := s.candidateNote(p, pin)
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
		lend(&res, rec, p, domain.ProofKeyTree, pin)
		return res, nil
	}
	return res, nil
}

// treeStart is where a tree-keyed verify begins: the commit's own note under
// the commit key, then the refusals made before any candidate is considered.
// With a pinned note object the own note is not read (pinnedStart). A
// validated result or a TreeRefusal is the answer.
func (s *Service) treeStart(commitish, noteObject string, trustedKeys []string) (VerifyResult, *pinnedNote, error) {
	if noteObject != "" {
		res, pin, err := s.pinnedStart(commitish, noteObject)
		if err == nil && len(trustedKeys) == 0 {
			res.TreeRefusal = treeNeedsKey
		}
		return res, pin, err
	}
	res, err := s.VerifyWithPolicy(commitish, ExternalReject, trustedKeys...)
	if err != nil {
		return res, nil, err
	}
	switch {
	case res.Validated:
		res.ProofKey, res.ProvenCommit = domain.ProofKeyCommit, res.SHA
	case len(trustedKeys) == 0:
		res.TreeRefusal = treeNeedsKey
	case res.Signed && !res.SignatureValid:
		res.TreeRefusal = ownNoteTampered
	}
	return res, nil, nil
}

const treeNeedsKey = "tree reuse needs a pinned signer (--key): an unpinned proof could come from anyone, a fork's run included"

// candidateNote is the note a candidate is judged on: the pinned object when
// there is one, otherwise what refs/notes/warden names for p.
func (s *Service) candidateNote(p string, pin *pinnedNote) (*domain.RunRecord, error) {
	if pin != nil {
		return pin.rec, nil
	}
	return s.repo.ReadNote(p)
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
// Its walks run over hash-verified objects only (warden#456): the diff and
// risk feed the effective policy a lent proof's fingerprint must match.
//
// It falls back to another base only where the gate does: no such branch on
// the remote, or no common ancestor (VerifiedMergeBaseOf's ("", nil)). Any
// error refuses. A walk that failed on a missing or forged object says
// nothing about where the gate's base was, and a fallback would let whoever
// broke the walk choose the diff the effective policy is resolved from.
func (s *Service) pushDiff(commit, branch, prBase string) (domain.DiffStats, error) {
	base, err := s.repo.VerifiedMergeBaseOf(commit, s.remote+"/"+branch)
	if err != nil {
		return domain.DiffStats{}, err
	}
	if base == "" {
		if base, err = s.firstPushBaseOf(commit, prBase); err != nil {
			return domain.DiffStats{}, err
		}
	}
	return s.repo.VerifiedDiffStatsBetween(base, commit)
}

func (s *Service) firstPushBaseOf(commit, prBase string) (string, error) {
	if prBase = strings.TrimSpace(prBase); prBase != "" {
		base, err := s.repo.VerifiedMergeBaseOf(commit, s.remote+"/"+prBase)
		if err != nil || base != "" {
			return base, err
		}
	}
	if ref, err := s.repo.DefaultBranchRef(s.remote); err == nil {
		if ref = strings.TrimSpace(ref); ref != "" {
			base, err := s.repo.VerifiedMergeBaseOf(commit, ref)
			if err != nil || base != "" {
				return base, err
			}
		}
	}
	return s.repo.EmptyTree()
}
