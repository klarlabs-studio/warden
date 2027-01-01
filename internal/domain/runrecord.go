package domain

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
)

// EvidenceEntry is one hash-chained evidence record as it appears in a git
// note (§9). It mirrors axi-go's domain.EvidenceRecord projected for storage,
// so `warden doctor` can re-verify the chain without importing the kernel.
type EvidenceEntry struct {
	Kind         string `json:"kind"`
	Source       string `json:"source"`
	Hash         string `json:"hash"`
	PreviousHash string `json:"previous_hash,omitempty"`
	Timestamp    int64  `json:"timestamp,omitempty"`
}

// DependencyManifest is one dependency lockfile captured in the SBOM: its
// ecosystem (inferred from the filename), repo-relative path, and a SHA-256
// digest of its contents, so a validated commit carries a signed fingerprint of
// its dependency sets.
type DependencyManifest struct {
	Ecosystem string `json:"ecosystem"`
	Path      string `json:"path"`
	Digest    string `json:"digest"`
}

// RunRecord is the payload written to refs/notes/warden for each validated
// commit (§9). It is the tamper-evident provenance a shared branch relies on.
type RunRecord struct {
	// NewerFormat marks a note that is not a run record but an envelope a later
	// warden wrote (see DecodeNote). The other fields are then empty: this
	// warden cannot read what the note says, only that it is one.
	NewerFormat bool `json:"-"`
	// Statement is set when the note is in format 2: the other fields are then
	// taken from it (see decodeStatement), and it is never written as JSON.
	Statement     *StatementNote `json:"-"`
	RunID         string         `json:"run_id"`
	Timestamp     string         `json:"timestamp"`
	WardenVersion string         `json:"warden_version"`
	// CommitSHA is the commit this record attests. It is part of the signed
	// payload, so a signature binds the provenance to exactly one commit — a
	// signed note cannot be transplanted onto (or replayed against) a different
	// commit. Empty only on legacy pre-binding notes, which then bind to nothing
	// and fail verification (fail-closed). See RunRecord.BindsTo and Service.Verify.
	CommitSHA string `json:"commit_sha,omitempty"`
	// ReattestedFrom, when set, is the SHA of an already-validated commit whose
	// tree this commit exactly reproduces (e.g. the gated PR head a squash-merge
	// collapsed). The evidence below is carried over from that run and this record
	// is re-signed locally, so a re-attestation is transparent: it asserts "the
	// same validated content, under a new commit id" — never a fresh validation.
	ReattestedFrom string `json:"reattested_from,omitempty"`
	// CarriedOriginal, when set, is the ORIGINAL record from ReattestedFrom, kept
	// intact with its own signature — the one that verifies against that commit.
	//
	// It exists because re-attestation cannot simply copy a signature. The
	// signature covers a payload containing CommitSHA, so a copied note would
	// verify while attesting the WRONG commit, and commit binding is precisely
	// what stops a signed note being transplanted. Re-signing locally is the
	// alternative, and it forces anything doing the repair — a CI runner at merge
	// time, say — to hold a roster-trusted signing key (#212 §7).
	//
	// Carrying the original whole avoids both. A verifier checks that this record
	// attests ReattestedFrom under a trusted key, and that the two commits have
	// IDENTICAL TREES — a fact read from git objects, not claimed by anyone. Every
	// step is independently checkable, so the re-attester needs no trust at all,
	// and needs no key.
	//
	// Always the ROOT original: re-attesting a re-attestation carries the record
	// that actually did the validating, never a chain of wrappers. See
	// RunRecord.Root.
	CarriedOriginal *RunRecord `json:"carried_original,omitempty"`
	// NotRechecked lists the commit-scoped steps of the relocated run that were
	// NOT re-run on this commit (ADR 0011). Set only on a re-attestation, whose
	// StepsRun then lists only the verdicts it does carry. A record with any
	// entry here is not a proof of CommitSHA: verify refuses it.
	//
	// Inside the signed payload deliberately. An older warden drops the field,
	// recomputes a different payload and fails the signature, and the reduced
	// StepsRun fails its carried-original comparison, so no older verifier
	// accepts a note a newer one refuses. verify does not trust this list to be
	// complete either: it recomputes the commit-scoped steps of the carried run
	// (Service.notRechecked), because a re-attester needs no trust.
	NotRechecked []StepName `json:"not_rechecked,omitempty"`
	// Rechecked, RecheckBase, SourceNote and RecheckScope mark a rechecked
	// note (ADR 0013): a re-attestation that re-ran the commit-scoped steps
	// against CommitSHA, so its StepsRun and Evidence are that re-run's own,
	// bound to CommitSHA, while CarriedOriginal supplies the tree-scoped
	// verdicts. Rechecked lists the steps re-run; RecheckBase is the trusted
	// base their diff was measured from; SourceNote is the object id of the
	// note of ReattestedFrom that was judged; RecheckScope is the fingerprint
	// the carried original's tree scope matched on the rechecking machine.
	//
	// All inside the signed payload and omitempty, as NotRechecked: an older
	// warden drops them, recomputes a different payload and fails the
	// signature, and a note without them is byte-identical to one written
	// before they existed. verify recomputes the sets they name rather than
	// trusting them (Service.verifyRechecked).
	Rechecked    []StepName   `json:"rechecked,omitempty"`
	RecheckBase  string       `json:"recheck_base,omitempty"`
	SourceNote   string       `json:"source_note,omitempty"`
	RecheckScope *Fingerprint `json:"recheck_scope,omitempty"`
	// CoversFrom is the commit this push started from: everything in
	// (CoversFrom, CommitSHA] was published by the same gated push. It is part of
	// the signed payload, so the span cannot be widened after the fact.
	//
	// A run validates ONE tree — the tip's, in the worktree. Attesting each
	// commit in a push individually would be a lie, since the intermediate trees
	// were never checked out. But recording only the commit throws away the other
	// half of what happened: a trusted signer ran the policy and vouched for the
	// span it pushed. Without the span, `verify --range` demands per-commit
	// provenance the gate never produces, so a perfectly ordinary
	// commit-commit-commit-push reads as two unverified commits forever (#86).
	//
	// Read it through SpanBase, never directly: a re-attestation's span is
	// not its own (#439).
	CoversFrom string              `json:"covers_from,omitempty"`
	Agent      map[StepName]string `json:"agent"`
	StepsRun   []StepName          `json:"steps_run"`
	// Environments is signed and present only for observed container checks.
	Environments map[StepName]ExecutionEnvironment `json:"environments,omitempty"`
	// StepPlatforms is the platform each step with a declared platform ran on
	// (Config.Platforms). Signed, and omitempty: a repository that declares
	// none writes the same note as before.
	StepPlatforms map[StepName]string `json:"step_platforms,omitempty"`
	// Lane and LaneCommit mark the record of a scheduled or release run
	// (ADR 0025), which is kept in a notes ref per platform. Such a record
	// leaves CommitSHA empty, so no warden, old or new, reads it as a push's
	// note: it would claim the push's checks with another run's.
	Lane       string `json:"lane,omitempty"`
	LaneCommit string `json:"lane_commit_sha,omitempty"`
	// LaneVerdict is how that run ended: LanePassed, LaneFailed or
	// LaneBlocked. A run that did not pass is recorded too.
	LaneVerdict       string                            `json:"lane_verdict,omitempty"`
	Observations      map[StepName]ContainerObservation `json:"observations,omitempty"`
	Contracts         map[StepName]ExecutionContract    `json:"contracts,omitempty"`
	MatchedRules      []string                          `json:"matched_rules"`
	EvidenceChainRoot string                            `json:"evidence_chain_root"`
	Evidence          []EvidenceEntry                   `json:"evidence"`
	// Deadlines is the timeout, in milliseconds, warden enforced on each step
	// that executed in this run. Written only under a profile that requires
	// shell timeouts (strict@3), so every other note keeps the payload older
	// verifiers sign over.
	Deadlines map[StepName]int64 `json:"deadlines_ms,omitempty"`
	// Dependencies is the SBOM: the dependency lockfiles present at validation,
	// each content-digested. Being part of the record, it is covered by the
	// evidence chain and the signature — a signed statement of exactly which
	// dependency sets were in the tree warden gated (§9).
	//
	// Read that literally: it attests the lockfiles the COMMIT carries, not the
	// packages the steps resolved against. Gitignored dependency directories are
	// exposed from the live checkout rather than reinstalled (see
	// git.exposeGitignoredDeps), so an installed tree that has drifted from the
	// lockfile is what a JS step actually saw. The digests are still exactly what
	// they say they are; they are not a claim that the run used them.
	Dependencies []DependencyManifest `json:"dependencies,omitempty"`
	// DependenciesDrifted records lockfiles whose installed packages did not
	// match at validation time. Empty means nothing was detected — which is
	// not the same as verified clean: detection needs an npm-style hidden
	// lockfile, so yarn, pnpm and never-installed trees report nothing.
	//
	// This exists so the record stops implying more than it knows. Dependencies
	// above digests the lockfiles the commit carries; when this field is
	// populated, the run demonstrably did NOT resolve against them. Being in
	// the record, it is covered by the evidence chain and the signature, so a
	// verifier reads the caveat rather than having to know it (#204).
	DependenciesDrifted []DepDrift `json:"dependencies_drifted,omitempty"`
	// AgentTrace notarizes an Agent Trace record that was present when this
	// commit was gated. Being inside the record, its digest is covered by the
	// evidence chain AND the signature — which is the whole point: the trace is
	// the agent's own claim about what it wrote, and this is what makes that
	// claim tamper-evident and anchored to a moment when the code was checked.
	//
	// Nil when no trace was configured or found, and omitempty so a note without
	// one stays byte-identical to a note written before this field existed.
	AgentTrace *AgentTraceRef `json:"agent_trace,omitempty"`
	// ExternalRun, when set, names the platform run that executed the checks —
	// warden did not run them itself (ADR 0003). It makes the record's claim
	// WEAKER and says so: "the signer vouches that run X reported these checks
	// passing", not "warden executed these checks".
	//
	// Inside the signed payload, so the reference cannot be attached to or
	// stripped from a signed note. omitempty so a note without one stays
	// byte-identical to a note written before this field existed.
	//
	// An older warden drops this field on unmarshal, recomputes SigningPayload
	// without it, and fails signature verification — so a verifier that pins a
	// signer rejects a claim it cannot understand, by construction. That is why
	// IsExternal records MUST be signed (see Validate).
	ExternalRun *ExternalRunRef `json:"external_run,omitempty"`
	// Profile, StepOutcomes, Approval and Authorship are written only when a
	// compliance profile is in force (ADR 0007). All of them are inside the signed payload
	// and omitempty, so a note written without a profile is byte-identical to
	// one written before they existed — and an older verifier that meets a
	// profiled note drops them, recomputes a different payload and fails the
	// signature, so a pinned older verifier fails closed. See profile_record.go.
	//
	// Profile is the profile the run was gated under, with the digest of the
	// definition the writer had built in.
	Profile *ProfileRef `json:"profile,omitempty"`
	// StepOutcomes is what warden observed of each step that ran through the
	// gate: executed, cached, predicted or skipped, and the agent it invoked.
	// StepsRun lists what the policy planned; this says what happened.
	StepOutcomes map[StepName]StepObservation `json:"step_outcomes,omitempty"`
	// Approval records how the run's approval gate was answered.
	Approval *ApprovalRef `json:"approval,omitempty"`
	// Authorship lists the agent declarations warden observed: matching
	// trailers on the attested commits and harness markers in the gating
	// process's environment (see authorship.go). Written only under a profile,
	// and only when something matched. It records declarations, never
	// authorship: a profiled note without it does not say a person wrote the
	// change.
	Authorship *AuthorshipSignals `json:"authorship,omitempty"`
	// Scope records which workspaces a monorepo run checked (design 0006 §4).
	// Nil means a full run: every note without it, which is every note a
	// repository without `workspaces:` writes, is byte-identical to one
	// written before the field existed.
	//
	// Inside the signed payload, so a partial check cannot be passed off as a
	// full one by deleting the field: an older warden drops it on unmarshal,
	// recomputes a different payload and fails the signature, and so does a
	// hand-edit. Verifiers refuse a record whose scope is not full by default
	// (see FullScope).
	Scope *RunScope `json:"scope,omitempty"`
	// Timings is how long each step and batch took (#432). It is metadata and
	// is EXCLUDED from SigningPayload, so an older verifier sees exactly the
	// payload it always did; it carries its own signature by the same key
	// instead (see RunTimings). Nil on every note written before it existed,
	// and omitempty so such a note is unchanged.
	Timings *RunTimings `json:"timings,omitempty"`
	// TreeScope, when set, is the run's tree-scoped claim (ADR 0010): the
	// commit's tree and the fingerprint its verdict depends on, signed apart
	// from the record. Like Timings it is EXCLUDED from SigningPayload, so an
	// older verifier reads a plain commit-bound proof and never reuses it for
	// another commit. Written only when the caller asked for the tree proof
	// key, and omitempty so every other note is unchanged.
	TreeScope *TreeScope `json:"tree_scope,omitempty"`
	// PublicKey is the signer's public key (§9). Its encoding follows Algorithm:
	// a base64 ed25519 key for warden's own signer, or an authorized_keys-style
	// "ssh-ed25519 AAAA…" line for an SSH signer. It is covered by Signature, so
	// it cannot be swapped without re-signing.
	PublicKey string `json:"public_key,omitempty"`
	// Signature is the signature over the record's SigningPayload. Empty on an
	// unsigned record.
	Signature string `json:"signature,omitempty"`
	// Algorithm names the signature scheme. EMPTY MEANS ed25519 — warden's
	// original and still-default per-machine key.
	//
	// The empty default is load-bearing rather than lazy. This field sits inside
	// SigningPayload, so any non-empty value changes the bytes a signature
	// covers; leaving it empty for the existing scheme keeps every note ever
	// written byte-identical and still verifiable. A new scheme opts in by
	// naming itself.
	Algorithm string `json:"algorithm,omitempty"`
}

// Signature algorithms. AlgorithmEd25519 is the zero value deliberately — see
// RunRecord.Algorithm.
const (
	// AlgorithmEd25519 is warden's own per-machine key, written as "" so notes
	// that predate this field are unchanged.
	AlgorithmEd25519 = ""
	// AlgorithmSSH is an SSHSIG signature from the developer's SSH key — the same
	// key git signs commits with, and one a forge already publishes, so a roster
	// can be checked against an identity someone else maintains.
	AlgorithmSSH = "ssh"
)

// SigningPayload is the canonical byte string a signature covers: the record
// with the Signature field cleared but PublicKey retained, so the key that
// signed a record is bound into its own signature. encoding/json emits struct
// fields in declaration order and map keys sorted, so the bytes are stable.
func (r RunRecord) SigningPayload() ([]byte, error) {
	r.Signature = "" // value receiver — clears only this copy's field
	// CarriedOriginal is excluded, and must stay excluded.
	//
	// Any field inside the payload changes the bytes every version signs over, so
	// a warden that predates the field unmarshals a note, drops what it does not
	// know, re-marshals, and computes a DIFFERENT payload. It then reports
	// "signature does not verify" — which reads as tampering, not as version
	// skew. Keeping the carried record out means an older verifier sees exactly
	// the payload it saw before and a re-attestation keeps verifying for it.
	//
	// Leaving it unsigned costs nothing, because it defends itself: the carried
	// record is only ever believed after ITS OWN signature verifies under a
	// trusted key and the two commits are shown to have identical trees. Swapping
	// in a different one requires a trusted signature over tree-identical
	// content, which is the legitimate case rather than an attack on it.
	r.CarriedOriginal = nil
	// Timings are excluded for the same version-skew reason, and because they
	// are metadata: nothing a verifier decides may depend on them. They are
	// signed separately (see TimingsSigningPayload).
	r.Timings = nil
	// The tree scope is excluded for the same version-skew reason. It is
	// signed separately, over a digest of this payload (TreeScopeSigningPayload).
	r.TreeScope = nil
	return json.Marshal(r)
}

// IsPlainReattest reports whether the record is not a rechecked note: an
// ordinary run, or a re-attestation that only relocated its run (ADR 0011).
// A rechecked note (ADR 0013) names the steps it re-ran.
func (r RunRecord) IsPlainReattest() bool { return len(r.Rechecked) == 0 }

// Integrity names what holds a sound note together, for people: format 1 links
// its evidence in a chain, format 2 is one signed statement.
func (r RunRecord) Integrity() string {
	if r.Statement != nil {
		return "signed statement"
	}
	return "chain-intact"
}

// Signed reports whether the record carries a signature.
func (r RunRecord) Signed() bool { return r.Signature != "" }

// BindsTo reports whether this record attests the given commit. A record with
// an empty CommitSHA (a legacy pre-binding note, or a hand-forged `{}` note)
// binds to no commit and never matches, so unbound notes fail closed. Because
// CommitSHA is inside SigningPayload, a signed record's binding cannot be
// altered without invalidating the signature — this is what makes a signed note
// non-transplantable.
func (r RunRecord) BindsTo(sha string) bool {
	return r.CommitSHA != "" && r.CommitSHA == sha
}

// Attests reports whether the record is a self-consistent, commit-bound
// attestation of sha: its evidence chain is intact and non-empty and it binds
// to sha. This is the minimum bar for `warden verify` to treat a commit as
// validated; pinning a trusted key (Service.Verify with --key) adds
// cryptographic trust on top.
func (r RunRecord) Attests(sha string) bool {
	return r.AttestDefect(sha) == ""
}

// Attestation defects, in the order Attests checks them.
const (
	// DefectLaneRecord: the record of a scheduled or release run (ADR 0025).
	// It says nothing about what a push of the commit checked.
	DefectLaneRecord = "this is the record of a scheduled or release run, not of a push"

	// DefectNewerFormat: the note is in a format of a later warden. It says
	// nothing against the commit: this warden is too old to judge it.
	DefectNewerFormat = "this note is in a newer format; upgrade warden"

	// DefectNoEvidence: the record recorded no steps at all.
	DefectNoEvidence = "no evidence recorded"
	// DefectChainBroken: the hash chain does not link up. This is the one that
	// genuinely suggests the record was altered after it was written.
	DefectChainBroken = "evidence chain broken"
	// DefectUnbound: the record is internally sound but describes a DIFFERENT
	// commit. The ordinary cause is a rewritten history — a rebase or a squash
	// moved the content to a new SHA and the note stayed with the old one. It is
	// not evidence that anyone altered anything.
	DefectUnbound = "note is bound to a different commit"
	// DefectSignatureInvalid: the record carries a signature that does not
	// verify over its payload (ADR 0014 §2). It was changed after it was
	// signed, or forged; no trust anchor is needed to see that. `warden verify`
	// has always refused such a note. Checked after the attestation defects,
	// so a note a rebase left behind is still named for that.
	DefectSignatureInvalid = "signature does not verify"
	// DefectUnbindable: the record names NO commit at all — CommitSHA is empty.
	//
	// Written by a warden from before records were commit-bound (the invariant
	// landed 2026-07-05, in 0.10.0). Such a note is honest about what it was: a
	// record that a run happened. It simply predates the field that would let
	// anyone tie that run to a particular commit, and no amount of re-attesting
	// can add one retroactively.
	//
	// Kept apart from DefectUnbound because the two need opposite responses and
	// the wrong one wastes real time. A note bound elsewhere is what a rebase
	// leaves behind and MAY be recoverable from a tree-identical commit; a note
	// bound to nothing never can be. Reporting the second as "history was
	// rewritten" names a cause that did not occur and sends the reader to
	// `reattest`, which will correctly do nothing and explain nothing.
	DefectUnbindable = "note names no commit (predates commit binding)"
)

// AttestDefect names why the record fails to attest sha, or "" when it attests.
//
// Attests folds three distinct failures into one boolean, and callers rendered
// that boolean as "TAMPERED". Two of the three have entirely innocent causes,
// and telling someone their history was tampered with because they rebased is
// the same over-accusation as calling an unpushed commit a bypass: it spends the
// reader's trust on a claim the data does not support. The gate is unchanged —
// all three still fail Attests, and verify still refuses them.
func (r RunRecord) AttestDefect(sha string) string {
	switch {
	case r.NewerFormat:
		return DefectNewerFormat
	case r.Statement != nil:
		return r.statementDefect(sha)
	case len(r.Evidence) == 0:
		return DefectNoEvidence
	case !r.VerifyChain():
		return DefectChainBroken
	case r.Lane != "":
		return DefectLaneRecord
	case r.CommitSHA == "":
		// Checked BEFORE the mismatch case: BindsTo is false for both, and
		// folding them together is what produced "note describes another
		// commit" about a note that describes none.
		return DefectUnbindable
	case !r.BindsTo(sha):
		return DefectUnbound
	default:
		return ""
	}
}

// Holds reports whether the record is a proof of sha that doctor can count:
// it attests sha, and a signature it carries verifies. An unsigned record
// holds as far as it goes: it makes no claim about a signer. Who signed is a
// separate question, asked only under a trust anchor (ADR 0014 §1).
func (r RunRecord) Holds(sha string) bool {
	return r.NoteDefect(sha) == ""
}

// NoteDefect names why the record does not hold for sha, or "" when it does:
// an attestation defect first (AttestDefect), then a signature that is
// present and does not verify.
func (r RunRecord) NoteDefect(sha string) string {
	if d := r.AttestDefect(sha); d != "" {
		return d
	}
	if r.Signed() && !r.VerifySignature() {
		return DefectSignatureInvalid
	}
	return ""
}

// VerifySignature reports whether the record's signature is a valid ed25519
// signature over its SigningPayload by the embedded public key. An unsigned or
// malformed record verifies false. This proves integrity and authenticity
// relative to the embedded key; binding that key to a trusted identity is the
// caller's job (pin the fingerprint — see SignerFingerprint).
func (r RunRecord) VerifySignature() bool {
	if n := r.Statement; n != nil {
		// Over the note's own bytes, and only for the commit and the key they
		// name: a copy of the record bound to another commit is not signed.
		return n.Provenance != nil && r.CommitSHA == n.commit && r.PublicKey == n.Provenance.Signer.PublicKey &&
			n.signedBy(r.Algorithm, r.PublicKey)
	}
	if r.Signature == "" || r.PublicKey == "" {
		return false
	}
	payload, err := r.SigningPayload()
	if err != nil {
		return false
	}
	return verifyBy(r.Algorithm, r.PublicKey, r.Signature, payload)
}

// verifyBy checks sig over payload under pubKey in the named scheme.
func verifyBy(algorithm, pubKey, sig string, payload []byte) bool {
	switch algorithm {
	case AlgorithmEd25519:
		return verifyEd25519Signature(pubKey, sig, payload)
	case AlgorithmSSH:
		return verifySSHSignature(pubKey, sig, payload)
	default:
		// An algorithm this warden does not implement verifies FALSE rather than
		// erroring past the check. A newer warden could write a scheme an older
		// one cannot read, and the safe reading of "I don't understand this
		// signature" is "unverified", never "fine".
		return false
	}
}

// verifyEd25519Signature checks warden's own per-machine key scheme.
func verifyEd25519Signature(pubKey, sig string, payload []byte) bool {
	pub, err := base64.StdEncoding.DecodeString(pubKey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		return false
	}
	return ed25519.Verify(pub, payload, raw)
}

// SignerFingerprint is a short, stable identifier for the signing key, for
// display and for pinning a trusted signer in CI (`warden verify --key`).
//
// It dispatches on Algorithm because the two schemes have different key
// encodings AND different fingerprint conventions. An SSH key renders in
// OpenSSH's own "SHA256:…" form deliberately: that is what `ssh-keygen -lf`
// prints and what a forge shows beside a registered key, so a roster entry can
// be checked against an identity nobody had to transcribe — which is the entire
// reason to sign with an SSH key rather than warden's own.
func (r RunRecord) SignerFingerprint() string {
	if r.Algorithm == AlgorithmSSH {
		return SSHKeyFingerprint(r.PublicKey)
	}
	return KeyFingerprint(r.PublicKey)
}

// KeyFingerprint hashes a base64 ed25519 public key to a 16-hex-char
// fingerprint. An unparseable key yields "".
func KeyFingerprint(publicKeyB64 string) string {
	pub, err := base64.StdEncoding.DecodeString(publicKeyB64)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return ""
	}
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:8])
}

// VerifyChain checks the record's evidence links: the recorded root must equal
// the first entry's hash and every entry's PreviousHash must equal the prior
// entry's hash. This detects reordering, truncation, or a rewritten root
// post-push. Full payload recomputation is intentionally out of scope — the
// note stores link hashes, not step payloads, to stay small (§9 tradeoff).
// This is domain logic: what makes a provenance chain intact is a property of
// the record itself, independent of how it was fetched.
func (r RunRecord) VerifyChain() bool {
	if len(r.Evidence) == 0 {
		return r.EvidenceChainRoot == ""
	}
	if r.EvidenceChainRoot != r.Evidence[0].Hash {
		return false
	}
	for i := 1; i < len(r.Evidence); i++ {
		if r.Evidence[i].PreviousHash != r.Evidence[i-1].Hash {
			return false
		}
	}
	return true
}

// Root returns the record that performed the original validation: the carried
// original when this is a re-attestation, otherwise the record itself.
//
// Re-attestation is transitive in practice — a squash of a squash, a trunk
// repaired twice — and nesting wrappers would make both the note and the
// verification unbounded. Carrying the root keeps a re-attestation exactly one
// level deep no matter how many times content is relocated, and keeps the claim
// honest: what is being carried is the run that actually checked the tree.
func (r RunRecord) Root() *RunRecord {
	if r.CarriedOriginal != nil {
		return r.CarriedOriginal.Root()
	}
	return &r
}

// SpanBase is the base of the push span this record vouches for, or "" when
// it vouches for its own commit alone.
//
// A re-attestation has no span of its own (#439). Its run gated a push of the
// SOURCE branch, so (CoversFrom, CommitSHA] read on the target branch names
// whatever landed there since the source branched: on main, every commit
// merged in the meantime, an unattested --no-verify push included. Older
// wardens copied the source's CoversFrom onto the relocated note; it is
// ignored here rather than trusted, whoever wrote it.
func (r *RunRecord) SpanBase() string {
	if r == nil || r.ReattestedFrom != "" {
		return ""
	}
	return r.CoversFrom
}

// ErrNewerNote refuses to replace a note this warden cannot read: it may be the
// only proof the commit has.
var ErrNewerNote = errors.New("the commit already has a note in a newer format, which this warden keeps; upgrade warden")

// DecodeNote reads the content of a note. A note in a signed envelope
// (payloadType) is a format 2 statement, or else of a later format: that
// decodes to a record marked NewerFormat, which attests nothing. So does a
// statement until its tree is confirmed (StatementNote.Confirm).
func DecodeNote(content []byte) (*RunRecord, error) {
	var envelope struct {
		PayloadType string `json:"payloadType"`
	}
	if err := json.Unmarshal(content, &envelope); err == nil && envelope.PayloadType != "" {
		return decodeStatement(content), nil
	}
	var rec RunRecord
	if err := json.Unmarshal(content, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}
