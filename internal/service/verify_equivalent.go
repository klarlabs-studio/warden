package service

import (
	"fmt"
	"slices"
	"strings"

	"go.klarlabs.de/warden/internal/domain"
)

// EquivalentOptions are the caller's inputs to an equivalence verify (ADR
// 0012). They come from the caller, never from the commit under test.
type EquivalentOptions struct {
	// Exclude names commits whose proofs the caller has ruled out, for
	// reasons warden cannot see (a note that never reached the remote). Each
	// is resolved like --commit; one that does not resolve fails the verify.
	// Exclusion only narrows: it never makes a candidate eligible and does
	// not touch the commit's own note.
	Exclude []string
	// NoteObject, when set, is the one note object the proof may come from
	// (kiln#239), as for the tree key: the commit its record names is the
	// only candidate, and no notes ref is read.
	NoteObject string
	// RetiredKeys: see TreeProofOptions.RetiredKeys (#501).
	RetiredKeys []domain.RetiredKey
	// TrustedAnchor, when set, is the full id of the reviewed commit the base
	// parent must be on the first-parent line of (#460), in place of the
	// remote's default branch ref, which nothing here can verify.
	TrustedAnchor string
}

// VerifyEquivalent verifies a commit C under the equivalent proof key: it
// accepts C's own note as Verify does and, failing that, the record of a
// noted commit P that differs from C only in its own metadata (ADR 0012).
// That is the shape of a merge result a gate built with --merge-result and
// the commit a forge's "update branch" made from the same head and base.
//
// P's record is accepted only when all of these hold, each refusal named:
//   - it verifies under a pinned key, is full-scope and local (not external,
//     not a re-attestation), and attests P;
//   - tree(C) == tree(P), read from git;
//   - C and P have the same ordered parents, read from git: exactly two, a
//     head and a base;
//   - the base parent is on the anchor's first-parent line, so a crafted
//     base cannot stand in for the reviewed branch;
//   - no step P's run ran is declared commit_scoped:, or has a command that
//     visibly reads the commit, in C's configuration or the base's;
//   - its run used no dependencies that drifted from the lockfiles.
//
// There is no fingerprint and no runner identity: the trust is the commit
// key's. It is read-only.
func (s *Service) VerifyEquivalent(commitish string, opts EquivalentOptions, trustedKeys ...string) (VerifyResult, error) {
	res, err := s.verifyEquivalent(commitish, opts, trustedKeys)
	res.RetiredKeys = slices.Clone(opts.RetiredKeys)
	return res, err
}

func (s *Service) verifyEquivalent(commitish string, opts EquivalentOptions, trustedKeys []string) (VerifyResult, error) {
	// Every verified walk of this verify shares one view (#459).
	defer s.repo.VerifiedSession()()
	s = s.WithPinnedRetiredKeys(opts.RetiredKeys)
	res, pin, err := s.equivalentStart(commitish, opts.NoteObject, trustedKeys)
	if err != nil || res.Validated || res.TreeRefusal != "" {
		return res, err
	}
	excluded, err := s.resolveExcluded(opts.Exclude)
	if err != nil {
		return res, err
	}
	// Best-effort, like the notes fetch: a merge result is on no branch, so a
	// fresh clone has its note but not the commit it sits on.
	_ = s.repo.FetchMergeRefs(s.remote)
	tree, err := s.repo.TreeSHA(res.SHA)
	if err != nil {
		return res, fmt.Errorf("tree of %s: %w", res.SHA, err)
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
	parents, err := s.repo.ParentsOf(res.SHA)
	if err != nil {
		return res, fmt.Errorf("parents of %s: %w", res.SHA, err)
	}
	anchor, err := s.anchorFor(opts.TrustedAnchor)
	if err != nil {
		res.TreeRefusal = "cannot find the trusted base: " + err.Error()
		return res, nil
	}
	res.AnchorCommit, res.AnchorSource = anchor.sha, anchor.source
	scoped, refusal := s.equivalenceBasis(res.SHA, parents, anchor)
	if refusal != "" {
		res.TreeRefusal = refusal
		return res, nil
	}
	// Every candidate is judged, so each refusal is reported whichever order
	// the notes list them in; the first acceptable one is lent. What is lent
	// is the record judged, never a second read of the note: a concurrent
	// notes fetch can replace or remove it in between.
	var lent *judgedNote
	var lentFrom string
	for _, p := range candidates {
		if excluded[p] {
			res.TreeCandidates = append(res.TreeCandidates, TreeCandidate{Commit: p, Refusals: []string{excludedByCaller}})
			continue
		}
		judged, refusals := s.equivalenceRefusals(p, pin, parents, scoped, trustedKeys)
		if s.equivalenceJudged != nil {
			s.equivalenceJudged(p)
		}
		switch {
		case len(refusals) > 0:
			res.TreeCandidates = append(res.TreeCandidates, TreeCandidate{Commit: p, Refusals: refusals})
		case lent == nil:
			lent, lentFrom = judged, p
		}
	}
	if lent == nil {
		return res, nil
	}
	lend(&res, lent, lentFrom, domain.ProofKeyEquivalent)
	return res, nil
}

// equivalentStart is treeStart for the equivalent key.
func (s *Service) equivalentStart(commitish, noteObject string, trustedKeys []string) (VerifyResult, *judgedNote, error) {
	if noteObject != "" {
		res, pin, err := s.pinnedStart(commitish, noteObject)
		if err == nil && len(trustedKeys) == 0 && len(s.retired) == 0 {
			res.TreeRefusal = equivNeedsKey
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
		res.TreeRefusal = equivNeedsKey
	case res.Signed && !res.SignatureValid:
		res.TreeRefusal = ownNoteTampered
	}
	return res, nil, nil
}

const equivNeedsKey = "an equivalent proof needs a pinned signer (--key): an unpinned proof could come from anyone, a fork's run included"

// equivalenceBasis checks what is about C alone: it is a two-parent merge,
// its base parent is on the anchor's first-parent line, and the base's
// configuration can be read. It returns the steps declared commit_scoped: by
// C's configuration or the base's, or why no equivalence can be considered.
func (s *Service) equivalenceBasis(c string, parents []string, anchor declAnchor) (scoped map[domain.StepName]bool, refusal string) {
	if len(parents) != 2 {
		return nil, fmt.Sprintf("%s has %d parent(s): an equivalent proof covers only a merge of a base into a head, parents [head, base]",
			shortSHA(c), len(parents))
	}
	base := parents[1]
	if anchor.sha == "" {
		return nil, anchor.why
	}
	fork, found, err := s.repo.MainlineFork(base, anchor.sha)
	if err != nil {
		return nil, "cannot place the base parent on " + anchor.name + ": " + err.Error()
	}
	if !found || fork != base {
		return nil, fmt.Sprintf("the base parent %s is not on %s's first-parent line: only a merge of the reviewed branch is covered", shortSHA(base), anchor.name)
	}
	scoped = map[domain.StepName]bool{}
	// C's tree is every candidate's tree, so its configuration is theirs. The
	// base's list counts too: a change can add an entry, never drop one.
	for _, rev := range []string{c, base} {
		cfg, _, err := s.configurationAt(rev)
		if err != nil {
			return nil, fmt.Sprintf("the configuration at %s cannot be read: %v", shortSHA(rev), err)
		}
		for _, st := range cfg.CommitScoped {
			scoped[domain.StepName(st)] = true
		}
		// A command that visibly reads the commit (its id, its log) is
		// commit-scoped without a declaration. An opaque one (make check, a
		// script) is not: it is lent unless declared (ADR 0012 §5).
		for st, cmd := range cfg.Commands {
			if domain.ReadsTheCommit(cmd) {
				scoped[domain.StepName(st)] = true
			}
		}
	}
	return scoped, ""
}

// equivalenceRefusals reads the note on p once (the pinned object, when there
// is one) and names every reason it may
// not stand for a commit with parents cParents. Empty means accept, and the
// record returned is the one judged: the only one that may be lent.
func (s *Service) equivalenceRefusals(p string, pin *judgedNote, cParents []string, scoped map[domain.StepName]bool, trustedKeys []string) (judged *judgedNote, refusals []string) {
	judged, err := s.candidateNote(p, pin)
	if err != nil || judged == nil {
		return nil, []string{"the note cannot be read"}
	}
	rec := judged.rec
	var out []string
	if defect := rec.AttestDefect(p); defect != "" {
		out = append(out, "the note does not attest "+shortSHA(p)+": "+defect)
	}
	if !rec.VerifySignature() {
		out = append(out, "the record's signature does not verify")
	} else if why := s.pinnedSignerRefusal(rec, p, trustedKeys); why != "" {
		out = append(out, why)
	}
	if rec.IsExternal() {
		out = append(out, "an external-run attestation: warden did not run the checks")
	}
	if !rec.FullScope() {
		out = append(out, "not full-scope: the run checked only the affected workspaces")
	}
	if rec.ReattestedFrom != "" || rec.CarriedOriginal != nil {
		out = append(out, "a re-attestation, not a run")
	}
	if len(rec.DependenciesDrifted) > 0 {
		locks := make([]string, len(rec.DependenciesDrifted))
		for i, d := range rec.DependenciesDrifted {
			locks[i] = d.Lockfile
		}
		out = append(out, "dependencies drifted: "+strings.Join(locks, ", ")+
			" (the checks ran on installed packages the commit's lockfiles do not specify)")
	}
	pParents, err := s.repo.ParentsOf(p)
	switch {
	case err != nil:
		out = append(out, "its parents cannot be read: "+err.Error())
	case !slices.Equal(pParents, cParents):
		out = append(out, "parents differ: "+shortSHA(p)+" has "+shortList(pParents)+", the commit has "+shortList(cParents))
	}
	var names []string
	for _, st := range rec.StepsRun {
		if scoped[st] {
			names = append(names, string(st))
		}
	}
	if len(names) > 0 {
		out = append(out, "commit-scoped steps: "+strings.Join(names, ", ")+" (declared commit_scoped:, or visibly reading the commit's id, message, author or date)")
	}
	return judged, out
}

// resolveExcluded resolves each commit-ish to its full commit id, for the
// tree and equivalent keys alike. One that does not name a commit is an
// error: an exclusion that silently matched nothing would lend the very proof
// the caller ruled out. The commit is read hash-verified (#456), so an object
// store holding other bytes under its id fails the verify instead of naming
// something else.
func (s *Service) resolveExcluded(commitish []string) (map[string]bool, error) {
	out := make(map[string]bool, len(commitish))
	for _, c := range commitish {
		// CommitAt would read "" as nothing at all and an option as a flag.
		if c = strings.TrimSpace(c); c == "" || strings.HasPrefix(c, "-") {
			return nil, fmt.Errorf("excluded commit %q is not a commit", c)
		}
		sha, found, err := s.repo.CommitAt(c)
		switch {
		case err != nil:
			return nil, fmt.Errorf("cannot resolve excluded commit %q: %w", c, err)
		case !found:
			return nil, fmt.Errorf("cannot resolve excluded commit %q: no such commit", c)
		}
		out[sha] = true
	}
	return out, nil
}

func shortList(shas []string) string {
	short := make([]string, len(shas))
	for i, s := range shas {
		short[i] = shortSHA(s)
	}
	return "[" + strings.Join(short, " ") + "]"
}
