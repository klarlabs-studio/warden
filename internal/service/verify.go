package service

import (
	"bytes"
	"fmt"
	"slices"

	"go.klarlabs.de/warden/internal/domain"
)

// VerifyResult is the outcome of checking one commit's provenance.
type VerifyResult struct {
	// AnchorCommit and AnchorSource are the trusted anchor a reuse verify
	// judged declarations against and where it came from: "caller", or
	// "ref <name>" when it was read from a ref nothing verifies (#460).
	AnchorCommit, AnchorSource string
	// RetiredKeys are the retired keys a proof-key verify was given
	// (--retired-key, #501), so a reuse decision shows what it trusted.
	RetiredKeys []domain.RetiredKey
	// PushBaseCommit and PushBaseSource are the commit the push diff was
	// measured from and where it came from, the same way; "empty tree" when
	// the gate's no-base case applied.
	PushBaseCommit, PushBaseSource string
	RequirementFailures            []string
	// Carried are the steps a validated re-checked note takes from its
	// original (ADR 0013). Set only after both notes were verified.
	Carried   []domain.StepName
	SHA       string
	Validated bool // a warden note exists and its evidence chain is intact
	Record    *domain.RunRecord
	// Signed reports whether the note carries a signature; SignatureValid whether
	// that signature verifies against its embedded key; Signer is the signer's
	// fingerprint. Trusted is true when the caller pinned trusted keys and the
	// signature both verifies and was made by one of them.
	Signed         bool
	SignatureValid bool
	Signer         string
	Trusted        bool
	// CarriedTrust records that Trusted was earned by the note's carried original
	// plus tree equality, rather than by the note's own signer. Reported so the
	// difference stays visible: the run that validated this content is somebody
	// else's, on a commit with a different id.
	CarriedTrust bool
	// External reports that the note attests an EXTERNAL run — CI ran the checks
	// and warden recorded the reference (ADR 0003). That claim is weaker than a
	// local attestation, so a caller enforcing a gate is entitled to know which
	// one it got.
	External bool
	// ExternalRefused is set when the note was otherwise sound and was rejected
	// ONLY because it is external and the policy did not allow it. Without it,
	// delivery can say nothing but "unverified", sending someone to look for a
	// missing note that is sitting right there.
	ExternalRefused bool
	// Affected reports that the note attests an AFFECTED-scope run: its
	// per-workspace checks ran only for the workspaces a change affected
	// (design 0006), or its scope is one this warden cannot read as full.
	Affected bool
	// ScopeRefused is set when the note was otherwise sound and was rejected
	// ONLY because its scope is not full. Delivery can then say "partial check"
	// rather than "unverified", which would send someone looking for a note
	// that is sitting right there.
	ScopeRefused bool
	// NotRechecked names the commit-scoped steps a re-attestation carries
	// without their having run on this commit (ADR 0011), recomputed rather
	// than read off the note. Non-empty means not validated. RecheckRefused is
	// set when the note was otherwise sound and was refused ONLY for that, so
	// delivery can name the fix (run the gate on this commit) instead of
	// reporting a bare "unverified".
	NotRechecked []domain.StepName
	// RecheckWhy says, for NotRechecked, why a step declared tree_safe is
	// among them: the trusted base that did not vouch for it, or why there
	// was none.
	RecheckWhy     []string
	RecheckRefused bool
	// ProofKey and ProvenCommit are set by a tree-keyed verify
	// (VerifyTreeKeyed) on a validated result: how the proof was reached, and
	// the commit it was made for — SHA itself under the commit key, another
	// commit with the same tree under the tree key (ADR 0010). Empty from
	// every other verify, which only ever accepts SHA's own note.
	ProofKey     domain.ProofKey
	ProvenCommit string
	// ProvenNote is the note object a validated proof was read from: the
	// object the caller pinned (--note-object, kiln#239), or unpinned the
	// blob refs/notes/warden held for ProvenCommit when the verify read it
	// (#442). The verify judged that object and no other. Pinned, it says
	// nothing about any ref or remote holding it: that, and ProvenCommit,
	// are the caller's to check.
	ProvenNote string
	// ProvenNoteHashVerified says ProvenNote's bytes were read once and
	// recomputed to hash to ProvenNote, in the repository's object format
	// (kiln#239): the record judged is that object's, not bytes the object
	// store served under its id. Pinned and unpinned reads both hash (#457).
	ProvenNoteHashVerified bool
	// TreeCandidates are the tree-identical proofs a tree-keyed verify
	// refused, each with its reasons, and TreeRefusal a reason that refused
	// tree reuse before any candidate was considered. Kept apart from "no
	// proof", which has no candidates at all.
	TreeCandidates []TreeCandidate
	TreeRefusal    string
	// Conformance holds one report per minimum compliance profile the caller
	// demanded (--min-profile, or a version 2 requirements file). Empty when
	// none was demanded.
	Conformance []ConformanceReport
}

// ExternalPolicy decides whether a verification accepts an external-run
// attestation (ADR 0003).
//
// The zero value REFUSES, deliberately. Every consumer of `warden verify` today
// means "warden ran the checks"; widening that silently on upgrade would weaken
// every gate already deployed, without anyone opting in. Accepting the weaker
// claim has to be a decision somebody made.
type ExternalPolicy int

const (
	// ExternalReject accepts local attestations only. The default.
	ExternalReject ExternalPolicy = iota
	// ExternalAllow accepts either kind.
	ExternalAllow
	// ExternalRequire accepts external attestations only — for a branch whose
	// policy is that CI, not a developer's machine, is the attester of record.
	ExternalRequire
)

// ScopePolicy decides whether a verification accepts a record of an
// affected-scope run (design 0006 §4).
//
// The zero value REFUSES, and it is the only policy this release has. An
// affected record says "these workspaces were checked; the rest were checked
// by an earlier full run and nothing they declare a dependency on changed",
// which is weaker than every existing consumer of `warden verify` means.
// Accepting it is a later, separate decision: it needs the verifier to
// recompute the selection from rules read at a trusted base, never from the
// candidate, and so is deliberately not a flag on the record's word.
type ScopePolicy int

// ScopeRejectAffected accepts full-scope records only: a record without a
// scope, or with a scope this warden reads as full. The default.
const ScopeRejectAffected ScopePolicy = iota

// Accepts reports whether the policy accepts rec's scope. Every value of the
// type, including one this warden does not define, accepts only full scope:
// widening it is not something an unrecognized number may do.
func (ScopePolicy) Accepts(rec *domain.RunRecord) bool {
	return rec != nil && rec.FullScope()
}

// Verify checks whether a single commit carries an intact warden validation
// note. It is the primitive behind `warden verify` and CI provenance-skip: CI
// can trust a validated commit and skip re-running the checks warden already
// ran. When trustedKeys is non-empty the note must also be signed by one of
// those pinned keys (given as full base64 public keys or fingerprints). Notes
// are fetched best-effort first so a fresh CI checkout sees them.
func (s *Service) Verify(commitish string, trustedKeys ...string) (VerifyResult, error) {
	return s.VerifyWithPolicy(commitish, ExternalReject, trustedKeys...)
}

// VerifyWithPolicy is Verify with an explicit decision about external-run
// attestations. Verify itself keeps the strict default, so every existing caller
// means exactly what it meant before this existed.
func (s *Service) VerifyWithPolicy(commitish string, policy ExternalPolicy, trustedKeys ...string) (VerifyResult, error) {
	if !s.readOnly {
		_ = s.repo.FetchNotes(s.remote) // best-effort; provenance is a side-channel
	}

	sha, err := s.repo.ResolveSHA(commitish)
	if err != nil {
		return VerifyResult{}, fmt.Errorf("resolve %q: %w", commitish, err)
	}
	rec, err := s.repo.ReadNote(sha)
	if err != nil {
		return VerifyResult{}, err
	}
	if rec == nil {
		return VerifyResult{SHA: sha}, nil
	}
	return s.judgeRecord(sha, rec, policy, trustedKeys), nil
}

// judgeRecord is verify's verdict on rec as sha's note, however the record
// was read: from refs/notes/warden for verify, or from the remote's notes
// commit for status publish (ADR 0015 §2.2), so both judge by one rule set.
func (s *Service) judgeRecord(sha string, rec *domain.RunRecord, policy ExternalPolicy, trustedKeys []string) VerifyResult {
	// Its checks walk the same history again and again: one view serves them.
	defer s.repo.SharedView()()
	res := VerifyResult{
		SHA: sha,
		// Attests requires an intact, non-empty evidence chain AND that the record
		// binds to this exact commit (rec.CommitSHA == sha). This closes two forgeries
		// the bare chain check allowed: an empty `{}` note (binds to nothing) and a
		// signed note transplanted from another commit (binds to that commit, not this).
		Validated:      rec.Attests(sha),
		Record:         rec,
		Signed:         rec.Signed(),
		SignatureValid: rec.VerifySignature(),
		Signer:         rec.SignerFingerprint(),
	}
	anchor := domain.TrustAnchor{Keys: trustedKeys, Retired: s.retired}
	judge := s.anchorJudge(anchor)
	if len(trustedKeys) > 0 || len(s.retired) > 0 {
		// A pinned run must attest this commit, signature-verify, and be signed by a
		// trusted key — otherwise it is not validated for provenance-skip. A
		// retired key counts only within its bound (#497).
		res.Trusted = res.SignatureValid && judge(rec, sha)
		// …unless it is a re-attestation carrying the original. Then the trust
		// comes from the carried record and the trees, not from whoever relocated
		// it, so an untrusted (or absent) local signature is not disqualifying.
		if !res.Trusted && s.carriedOriginalHolds(sha, rec, judge) {
			res.Trusted = true
			res.CarriedTrust = true
		}
		res.Validated = res.Validated && res.Trusted
	}
	// A signature that is present but does not verify means the note was edited
	// after it was signed. An unsigned note may still validate without a pinned
	// key (pinning is what makes provenance trusted), but a broken signature is
	// positive evidence of tampering, so it never validates. A re-attestation
	// whose trust comes from the carried original is the one exception the
	// pinned branch above already decided.
	if res.Signed && !res.SignatureValid && !res.CarriedTrust {
		res.Validated = false
	}

	// The external-run policy is applied LAST, over an otherwise-decided result,
	// so "this note is fine but you did not ask for this kind" stays reportable
	// as its own thing rather than collapsing into a bare "unverified".
	res.External = rec.IsExternal()
	switch {
	case res.External && policy == ExternalReject:
		res.ExternalRefused = res.Validated
		res.Validated = false
	case res.External && res.Validated:
		// An external record that reaches here must still satisfy its own
		// invariants: bound to THIS commit, and signed. A note that fails them was
		// written by something that did not go through warden's writer, so the
		// safe reading is that it is not an attestation at all.
		if err := rec.ValidateExternal(); err != nil || !res.SignatureValid {
			res.Validated = false
		}
	case !res.External && policy == ExternalRequire:
		res.ExternalRefused = res.Validated
		res.Validated = false
	}

	// The scope policy, likewise, over an otherwise-decided result, so a sound
	// note refused only for being a partial check is reported as exactly that.
	res.Affected = !rec.FullScope()
	if !ScopeRejectAffected.Accepts(rec) {
		res.ScopeRefused = res.Validated
		res.Validated = false
	}

	// A rechecked note (ADR 0013) is judged on its own terms: everything
	// it carries and re-ran is recomputed, and it must hold all of it.
	if !rec.IsPlainReattest() {
		why := s.recheckObstacles(sha, rec, trustedKeys, nil)
		if len(s.retired) > 0 {
			// Each signer at its own commit: the note here, a carried
			// original at the commit it attests.
			why = s.recheckObstaclesBy(sha, rec, nil, func(declAnchor) (signerJudge, error) { return judge, nil })
		}
		if len(why) > 0 {
			res.RecheckWhy = why
			res.RecheckRefused = res.Validated
			res.Validated = false
		}
		if res.Validated {
			res.Carried = s.carriedSteps(sha, rec, nil)
		}
		return res
	}
	// Last: a re-attestation carries only the verdicts that depend on the
	// tree alone (ADR 0011). Applied to every re-attestation, written by any
	// warden, because the re-attester needs no trust and so its shape proves
	// nothing.
	if res.NotRechecked, res.RecheckWhy = s.notRecheckedWhy(sha, rec, nil); len(res.NotRechecked) > 0 {
		res.RecheckRefused = res.Validated
		res.Validated = false
	}
	return res
}

// keyTrusted reports whether the record's signer matches any pinned key, given
// either as a full base64 public key or as a fingerprint (see
// domain.RunRecord.SignedByAny, which the writer's anchor search shares).
func keyTrusted(rec *domain.RunRecord, trustedKeys []string) bool {
	return rec.SignedByAny(trustedKeys)
}

// carriedOriginalHolds decides whether a re-attestation is trustworthy on the
// strength of the record it carries, rather than on who signed the note.
//
// Re-attestation used to re-sign with the local key, which meant the repair
// could only be done by a machine already on the roster. A merge-time CI job —
// the one place the repair can happen automatically, because it is the only
// moment the squash commit and the source branch both exist — has an ephemeral
// key, so its notes were correctly rejected by the repo's own roster (#212 §7).
//
// The way out is that a re-attestation makes a claim nobody needs to be trusted
// for. All three parts are checkable:
//
//  1. the carried record is validly signed by a TRUSTED key, and attests the
//     source commit — this is the original validation, untouched;
//  2. the source and target commits have IDENTICAL TREES, read from git objects
//     rather than asserted by the note;
//  3. the note under inspection is bound to the target.
//
// Together those say: this exact content was validated by a run we trust. The
// re-attester contributes only the pointer, and a wrong pointer fails (2).
//
// Both commits must still exist for (2) — which is why attested commits are
// anchored (#212 §3). A pruned source is not a verification failure to paper
// over: without the tree comparison there is nothing here but a claim.
func (s *Service) carriedOriginalHolds(target string, rec *domain.RunRecord, trusted signerJudge) bool {
	// A rechecked note (ADR 0013) vouches for its own run of repository
	// code: who signed it matters, so it earns no trust from its original.
	if rec == nil || rec.ReattestedFrom == "" || rec.CarriedOriginal == nil || !rec.IsPlainReattest() {
		return false
	}
	orig := rec.CarriedOriginal
	if rec.Statement != nil {
		// Format 2: decoding took every verdict of the note from the original
		// (carryOriginal), so there is no outer claim to compare.
		return s.originalHolds(target, rec, trusted)
	}
	// Only relocation and signer metadata may differ from the trusted claim,
	// plus, on a partial re-attestation (ADR 0011), the verdicts it declines
	// to carry: exactly those steps leave StepsRun and are named in
	// NotRechecked. The record is not a proof either way (verify refuses it
	// for NotRechecked); reading its trust correctly keeps the reason honest.
	carried := *rec
	if len(rec.NotRechecked) > 0 {
		if !slices.Equal(rec.StepsRun, withoutSteps(orig.StepsRun, rec.NotRechecked)) {
			return false
		}
		carried.StepsRun, carried.NotRechecked = orig.StepsRun, nil
	}
	// The span is dropped on relocation (#439), never changed: an absent
	// one compares as the original's, any other must equal it.
	if rec.CoversFrom == "" {
		carried.CoversFrom = orig.CoversFrom
	}
	carried.CommitSHA = orig.CommitSHA
	carried.ReattestedFrom = orig.ReattestedFrom
	carried.PublicKey = orig.PublicKey
	carried.Algorithm = orig.Algorithm
	outerPayload, outerErr := carried.SigningPayload()
	originalPayload, originalErr := orig.SigningPayload()
	if outerErr != nil || originalErr != nil || !bytes.Equal(outerPayload, originalPayload) {
		return false
	}
	return s.originalHolds(target, rec, trusted)
}

// originalHolds reports whether the original that rec carries is a trusted
// proof of its own commit, and that commit has target's tree.
func (s *Service) originalHolds(target string, rec *domain.RunRecord, trusted signerJudge) bool {
	orig := rec.CarriedOriginal
	// The carried record must be the real thing: bound to the source commit,
	// chain intact, signature valid, signer on the roster. Anything less and this
	// is just a note claiming to quote one.
	if orig.IsExternal() || !orig.Attests(rec.ReattestedFrom) || !orig.VerifySignature() || !trusted(orig, rec.ReattestedFrom) {
		return false
	}
	// And the content must actually be the same content. This is the step that
	// makes the re-attester's honesty irrelevant.
	srcTree, err := s.repo.TreeSHA(rec.ReattestedFrom)
	if err != nil {
		return false
	}
	tgtTree, err := s.repo.TreeSHA(target)
	if err != nil || srcTree != tgtTree {
		return false
	}
	return true
}

// judgeKeys judges every signer against one key set, wherever it signed:
// pinned keys, which have no retired bound.
func judgeKeys(keys []string) signerJudge {
	return func(r *domain.RunRecord, _ string) bool { return keyTrusted(r, keys) }
}
