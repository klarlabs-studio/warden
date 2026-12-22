package service

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/git"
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
	// TrustedAnchor, when set, is the full id of the reviewed commit reuse
	// declarations are judged against (#460), in place of the remote's
	// default branch ref, which nothing here can verify.
	TrustedAnchor string
	// RetiredKeys are the retired keys the caller pinned (--retired-key,
	// #501): each vouches for a candidate only when the candidate is its
	// last_signed or an ancestor of it, read over verified objects. Like the
	// pinned keys they come from the caller, never from the checkout.
	RetiredKeys []domain.RetiredKey
	// PushBase, when set, is the full id of the commit the push diff is
	// measured from (#460), in place of the remote branch refs. It must be an
	// ancestor of the commit.
	PushBase string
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
	res, err := s.verifyTreeKeyed(commitish, opts, trustedKeys)
	res.RetiredKeys = slices.Clone(opts.RetiredKeys)
	return res, err
}

func (s *Service) verifyTreeKeyed(commitish string, opts TreeProofOptions, trustedKeys []string) (VerifyResult, error) {
	// Every verified walk of this verify shares one view (#459).
	defer s.repo.VerifiedSession()()
	s = s.WithPinnedRetiredKeys(opts.RetiredKeys)
	if strings.TrimSpace(opts.Branch) == "" {
		return VerifyResult{}, errors.New("the tree proof key needs --branch: the branch a commit is gated for decides its effective policy")
	}
	if strings.TrimSpace(opts.Runner) == "" {
		return VerifyResult{}, errors.New("the tree proof key needs --runner: the runner identity covers what the tool probe cannot see")
	}
	res, pin, err := s.treeStart(commitish, opts.NoteObject, trustedKeys)
	if err == nil && res.Validated && res.Record != nil && len(res.Record.Rechecked) > 0 {
		s.requireRecheckScope(&res, opts)
	}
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
	want, resolved, base, err := s.treeFingerprint(res.SHA, opts.Branch, opts.Runner, opts.PushBase)
	res.PushBaseCommit, res.PushBaseSource = base.commit, base.source
	if err != nil {
		res.TreeRefusal = "cannot compute this commit's fingerprint: " + err.Error()
		return res, nil
	}
	anchor, err := s.anchorFor(opts.TrustedAnchor)
	if err != nil {
		res.TreeRefusal = "cannot find the trusted base: " + err.Error()
		return res, nil
	}
	res.AnchorCommit, res.AnchorSource = anchor.sha, anchor.source
	if opts.TrustedAnchor != "" && anchor.sha == "" {
		// A pin the caller made and warden cannot honor is no anchor at all;
		// falling back to the ref would answer a question nobody asked.
		res.TreeRefusal = anchor.why
		return res, nil
	}
	for _, p := range candidates {
		if excluded[p] {
			res.TreeCandidates = append(res.TreeCandidates, TreeCandidate{Commit: p, Refusals: []string{excludedByCaller}})
			continue
		}
		judged, err := s.candidateNote(p, pin)
		if err != nil || judged == nil {
			res.TreeCandidates = append(res.TreeCandidates, TreeCandidate{Commit: p, Refusals: []string{"the note cannot be read"}})
			continue
		}
		// The reuse declarations are judged against the trusted bases of both
		// C and P (#440): after a rebase-merge, C's own parent can carry the
		// declaration P's series introduced.
		obstacles := s.reuseObstacles(resolved, anchor, res.SHA, p)
		rec := judged.rec
		refusals := treeRefusals(rec, p, tree, want, obstacles, s.pinnedSignerRefusal(rec, p, trustedKeys))
		if len(refusals) > 0 {
			res.TreeCandidates = append(res.TreeCandidates, TreeCandidate{Commit: p, Refusals: refusals})
			continue
		}
		lend(&res, judged, p, domain.ProofKeyTree)
		return res, nil
	}
	return res, nil
}

// requireRecheckScope holds a rechecked note on the commit itself to the
// caller's environment (ADR 0013 §5): under the tree key, the fingerprint
// this machine computes for the commit, with the caller's branch, runner and
// push base, must equal the note's recheck_scope, as ADR 0010 §6 requires
// for any reuse. The commit key alone judges the note without an
// environment; a caller who asked for the tree key asked for this one.
func (s *Service) requireRecheckScope(res *VerifyResult, opts TreeProofOptions) {
	refuse := func(why string) {
		res.Validated, res.ProofKey, res.ProvenCommit = false, "", ""
		res.TreeRefusal = why
	}
	scope := res.Record.RecheckScope
	if scope == nil {
		refuse("the commit's rechecked note has no recheck_scope")
		return
	}
	want, _, base, err := s.treeFingerprint(res.SHA, opts.Branch, opts.Runner, opts.PushBase)
	res.PushBaseCommit, res.PushBaseSource = base.commit, base.source
	if err != nil {
		refuse("cannot compute this commit's fingerprint: " + err.Error())
		return
	}
	if mm := want.Mismatches(*scope); len(mm) > 0 {
		refuse("the commit's rechecked note was made in another environment: its recheck_scope differs from this machine's fingerprint in " + strings.Join(mm, ", "))
	}
}

// treeStart is where a tree-keyed verify begins: the commit's own note under
// the commit key, then the refusals made before any candidate is considered.
// With a pinned note object the own note is not read (pinnedStart). A
// validated result or a TreeRefusal is the answer.
func (s *Service) treeStart(commitish, noteObject string, trustedKeys []string) (VerifyResult, *judgedNote, error) {
	if noteObject != "" {
		res, pin, err := s.pinnedStart(commitish, noteObject)
		if err == nil && len(trustedKeys) == 0 && len(s.retired) == 0 {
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
	case len(trustedKeys) == 0 && len(s.retired) == 0:
		res.TreeRefusal = treeNeedsKey
	case res.Signed && !res.SignatureValid:
		res.TreeRefusal = ownNoteTampered
	}
	return res, nil, nil
}

const treeNeedsKey = "tree reuse needs a pinned signer (--key): an unpinned proof could come from anyone, a fork's run included"

// candidateNote is the note P is judged by: the pinned object when the
// caller named one, else P's note in refs/notes/warden, read hash-verified
// and named by its object id (#442), so the verdict can say which object it
// judged. A candidate with no note is (nil, nil).
func (s *Service) candidateNote(p string, pin *judgedNote) (*judgedNote, error) {
	if pin != nil {
		return pin, nil
	}
	obj, blob, err := s.repo.ReadNoteOf(p)
	if err != nil || obj == nil {
		return nil, err
	}
	return &judgedNote{oid: blob, rec: obj.Record, hashedID: obj.HashedID}, nil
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

// pinnedSignerRefusal is why rec's signer may not vouch for candidate p under
// a proof key, or "" when it may: a pinned key, or a pinned retired key whose
// last_signed is p or a descendant of p (#501). Only the caller's pins count.
func (s *Service) pinnedSignerRefusal(rec *domain.RunRecord, p string, trustedKeys []string) string {
	anchor := domain.TrustAnchor{Keys: trustedKeys, Retired: s.retired}
	if s.anchorJudge(anchor)(rec, p) {
		return ""
	}
	if r, ok := retiredSigner(rec, anchor); ok {
		return s.retiredRefusal(p, rec.SignerFingerprint(), r)
	}
	return "not signed by a pinned key (signer " + rec.SignerFingerprint() + ")"
}

// treeRefusals names every reason rec, the note on candidate p, may not stand
// for a commit with tree cTree and fingerprint want. Empty means accept.
//
// signerRefused is why rec's signer may not vouch for p (pinnedSignerRefusal),
// or "" when it may.
func treeRefusals(rec *domain.RunRecord, p, cTree string, want domain.Fingerprint, obstacles []string, signerRefused string) []string {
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
	} else if signerRefused != "" {
		add(signerRefused)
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
	if !scope.Readable() {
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
	if !scope.BindsOperatorConfig() {
		// A version 1 scope predates the operator configuration: it is
		// judged on what it does bind, as it always was (ADR 0013 §2).
		want.OperatorConfig = ""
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
func (s *Service) treeFingerprint(commit, branch, runner, pushBase string) (domain.Fingerprint, domain.ResolvedPolicy, pushBaseOf, error) {
	if s.toolchain == nil {
		return domain.Fingerprint{}, domain.ResolvedPolicy{}, pushBaseOf{}, errors.New("this warden cannot observe the toolchain")
	}
	cfg, _, err := s.configurationAt(commit)
	if err != nil {
		return domain.Fingerprint{}, domain.ResolvedPolicy{}, pushBaseOf{}, fmt.Errorf("configuration at %s: %w", shortSHA(commit), err)
	}
	base, err := s.pushBase(commit, branch, cfg.PR.Base, pushBase)
	if err != nil {
		return domain.Fingerprint{}, domain.ResolvedPolicy{}, base, err
	}
	diff, err := s.repo.VerifiedDiffStatsBetween(base.commit, commit)
	if err != nil {
		return domain.Fingerprint{}, domain.ResolvedPolicy{}, base, err
	}
	resolved := application.EffectivePolicy(cfg, domain.PrePush, branch, diff)
	fp, err := application.ComputeFingerprint(resolved, s.version, runner, s.toolchain)
	if err != nil {
		return domain.Fingerprint{}, domain.ResolvedPolicy{}, base, err
	}
	return fp, resolved, base, nil
}

// pushBaseOf is the commit a push diff is measured from and where it came
// from (#460): "caller", "ref <name>" or "empty tree".
type pushBaseOf struct {
	commit, source string
}

// pushBase is where the gate measured the push from: the caller's pin, or
// else the merge base with the branch as the remote last had it, else with
// the PR base or the default branch, else the empty tree, as the gate does.
//
// The refs are read as the repository has them; nothing here verifies them
// (#460), which is what the pin is for. A pin must be a full object id of an
// ancestor of the commit, read through the verified view.
//
// The walks run in the verified view (#456): a walk that fails is an error,
// never a reason to fall back to another base, because whoever broke the walk
// would then choose the diff the effective policy is resolved from. Only the
// gate's own fallback cases fall through: a branch not on the remote yet, or
// no common ancestor.
func (s *Service) pushBase(commit, branch, prBase, pin string) (pushBaseOf, error) {
	if pin != "" {
		if !git.IsObjectID(pin) {
			return pushBaseOf{}, fmt.Errorf("the push base %q is not a full object id", pin)
		}
		base, err := s.repo.VerifiedMergeBaseOf(commit, pin)
		if err != nil {
			return pushBaseOf{}, fmt.Errorf("the push base %s: %w", shortSHA(pin), err)
		}
		if base != pin {
			return pushBaseOf{}, fmt.Errorf("the push base %s is not an ancestor of %s", shortSHA(pin), shortSHA(commit))
		}
		return pushBaseOf{commit: pin, source: "caller"}, nil
	}
	refs := []string{s.remote + "/" + branch}
	if prBase = strings.TrimSpace(prBase); prBase != "" {
		refs = append(refs, s.remote+"/"+prBase)
	}
	if ref, err := s.repo.DefaultBranchRef(s.remote); err == nil && strings.TrimSpace(ref) != "" {
		refs = append(refs, strings.TrimSpace(ref))
	}
	for _, ref := range refs {
		base, err := s.repo.VerifiedMergeBaseOf(commit, ref)
		if err != nil {
			return pushBaseOf{}, err
		}
		if base != "" {
			return pushBaseOf{commit: base, source: "ref refs/remotes/" + ref}, nil
		}
	}
	empty, err := s.repo.EmptyTree()
	return pushBaseOf{commit: empty, source: "empty tree"}, err
}
