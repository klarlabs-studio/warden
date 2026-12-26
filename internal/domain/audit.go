package domain

// CommitStatus is one commit's provenance line in an audit (§9). It is a domain
// value object: the classification (verified/intact/unverified) is a property
// of the commit-plus-note, computed by the domain, not the delivery layer.
type CommitStatus struct {
	SHA     string
	Author  string
	Date    string
	Subject string
	// HasNote is true when a refs/notes/warden record exists for the commit.
	HasNote bool
	// ChainIntact reports whether the note's evidence chain verified.
	ChainIntact bool
	// Integrity says what holds an intact note together (RunRecord.Integrity).
	Integrity string `json:"-"`
	// NoteDefect names WHY a note failed to attest its commit, when one did.
	// Empty when ChainIntact. See RunRecord.AttestDefect: "TAMPERED" was being
	// printed for three different failures, two of them innocent.
	NoteDefect string `json:"note_defect,omitempty"`
	RunID      string
	Steps      []StepName
	// CoveredBy names a validated commit whose signed push span published this
	// one — everything in (CoversFrom, tip] went out together, gated as a unit.
	//
	// A run validates ONE tree, the tip's, so warden deliberately does not attest
	// each commit of a multi-commit push individually: that would assert checks
	// which never ran against those trees. What it does assert is the span. A
	// commit inside a trusted span was published by a gated push and is NOT a
	// bypass, even though it carries no note of its own.
	CoveredBy string `json:"covered_by,omitempty"`
	// CoverRefusedBy names a push tip whose note claims this commit's span
	// but does not hold (ADR 0014 row 9): its signature does not verify. The
	// push record claims the commit was gated, so it is not called a bypass;
	// that record's proof fails, so it is not covered either: nothing proves
	// it was gated. CoverRefusedWhy is the tip's defect.
	// A span that holds (CoveredBy) wins over one that does not.
	CoverRefusedBy  string `json:"cover_refused_by,omitempty"`
	CoverRefusedWhy string `json:"cover_refused_why,omitempty"`
	// SignerRefused says why the commit's intact note is not evidence under
	// the trust anchor (ADR 0014 row 3): "unsigned", or "signed by a key
	// outside the roster (FP)". Set only when signers are judged, and never
	// for a re-attestation whose carried original holds under the anchor.
	SignerRefused string `json:"signer_refused,omitempty"`
	// SignersJudged records that the commit was classified under a trust
	// anchor (ADR 0014 §1). It decides row 12: a gap whose tree was gated
	// only under an unanchored key is unverified under an anchor, and
	// unattributable without one (#488).
	SignersJudged bool `json:"signers_judged,omitempty"`
	// PreSpanProvenance marks a gap whose surrounding provenance was written by a
	// warden too old to record a push span.
	//
	// warden validates one tree per run, so the intermediate commits of a
	// multi-commit push get no note — the span is what vouches for them. Spans
	// arrived in v0.19.0. A gap next to a note written before that could be an
	// intermediate commit of a gated push OR a real bypass, and NOTHING
	// distinguishes them: the information was never written down.
	//
	// Reporting such a commit as bypassed asserts more than the data supports.
	// Reporting it as verified asserts more still. It is unattributable, and
	// saying so is the only honest reading.
	PreSpanProvenance bool `json:"pre_span_provenance,omitempty"`
	// NoRemoteRef marks a gap on a branch with no remote-tracking ref — nothing
	// on it has ever been pushed.
	//
	// warden's provenance note is written by the PRE-PUSH gate. A branch that was
	// never pushed never reached that gate, so its commits carry no note for a
	// reason that has nothing to do with anyone routing around anything. Calling
	// them bypasses accuses someone of evading a gate that was never reachable.
	//
	// Same shape as PreSpanProvenance, one step earlier: the absence of a note is
	// evidence of a bypass only once warden had both the ABILITY and the
	// OPPORTUNITY to write one.
	NoRemoteRef bool `json:"no_remote_ref,omitempty"`
	// ReattestableFrom names a validated commit that reproduces this commit's
	// tree exactly, when one exists and this commit has no note of its own — the
	// squash-merge signature. It turns a bare UNVERIFIED into an actionable one:
	// the content WAS gated, under a different commit id, and `warden reattest`
	// can bind that proof to this SHA. Empty when nothing content-identical is
	// validated, which is the genuine "never gated" case.
	ReattestableFrom string
	// UntrustedSourceFrom names a commit that reproduces this commit's tree
	// exactly and whose note attests it with a valid signature, by a key this
	// machine does not trust (UntrustedSigner), when no trusted source exists
	// (#485). The content was gated, but warden cannot say by whom it trusts:
	// that is not a bypass, and not a repair reattest would accept either.
	UntrustedSourceFrom string `json:"untrusted_source_from,omitempty"`
	UntrustedSigner     string `json:"untrusted_signer,omitempty"`
	// Affected marks a commit whose provenance is an affected-scope run
	// (design 0006): its own intact note, or the note whose push span covers
	// it, records that the per-workspace checks ran only for the workspaces
	// the change affected. Such a commit was gated, so it is no bypass; it is
	// not verified either, because `warden verify` refuses the note by
	// default. Counts tallies it apart from both.
	Affected bool `json:"affected,omitempty"`
	// Scope labels an Affected commit's scope, e.g. "affected 3/12".
	Scope string `json:"scope,omitempty"`
	// NotRechecked marks a commit whose intact note re-attests a
	// tree-identical commit's run, and names that run's commit-scoped steps,
	// which were never re-run on this commit (ADR 0011). The content was
	// gated, so this is no bypass; it is not verified either, because
	// `warden verify` refuses the note. Counts tallies it apart from both.
	NotRechecked []StepName `json:"not_rechecked,omitempty"`
	// NotRecheckedWhy says why a step declared tree_safe is in NotRechecked:
	// the trusted base that did not vouch for it, or why there was none.
	NotRecheckedWhy []string `json:"not_rechecked_why,omitempty"`
	// RecheckRefused names why the commit's rechecked note (ADR 0013) is
	// not a proof of it, recomputed as verify does. Empty for every other
	// note, and for a rechecked note that holds. A commit with any entry is
	// unverified: the note claims a re-run warden cannot stand behind.
	RecheckRefused []string `json:"recheck_refused,omitempty"`
}

// MarkAffected records that rec, the commit's own note or the one whose span
// covers it, attests an affected-scope run. A full-scope record changes
// nothing.
func (c *CommitStatus) MarkAffected(rec *RunRecord) {
	if rec == nil || rec.FullScope() {
		return
	}
	c.Affected = true
	scope := rec.Scope
	if scope == nil && rec.CarriedOriginal != nil {
		scope = rec.CarriedOriginal.Scope
	}
	c.Scope = scope.Label()
	if c.Scope == "" {
		c.Scope = string(SelectionAffected)
	}
}

// Verified reports whether the commit's own note is a proof of it: exactly
// the commits Counts tallies as Verified. Every surface that says "verified"
// or "passed the gate" reads this rather than ChainIntact, which a refused
// rechecked note, a not-rechecked one and an affected-scope one all share
// (#493).
func (c CommitStatus) Verified() bool {
	return c.HasNote && c.ChainIntact && c.SignerRefused == "" && len(c.RecheckRefused) == 0 && len(c.NotRechecked) == 0 && !c.Affected
}

// Reattestable reports whether this commit is an un-noted commit whose content
// a validated commit already covers — i.e. the gap is recoverable rather than a
// real hole in the history.
func (c CommitStatus) Reattestable() bool {
	return !c.HasNote && !c.Covered() && !c.CoverRefused() && c.ReattestableFrom != ""
}

// Commit states.
//
// The predicates below PARTITION every commit: exactly one of HasNote, Covered,
// CoverRefused, Reattestable, Unpushed, Unattributable, GatedUntrusted and
// Bypassed holds. That is not
// decoration — the fleet rollup sums the buckets, so an overlap double-counts
// and a hole loses a commit entirely. TestCommitStates_Partition enforces it
// across every combination of the underlying fields, which is what made it safe
// to add Unpushed as a sixth state: the test failed until it was made exclusive,
// exactly as its comment promised.
//
// Ordered strongest-claim-first. Unpushed outranks Unattributable because
// "never pushed" is a definite fact about the branch, while pre-span provenance
// is an ambiguity; a definite explanation beats an ambiguous one.

// Covered reports whether a gated push span published this commit. Such a commit
// has no note of its own and needs none: the span is the claim warden actually
// makes about a multi-commit push.
func (c CommitStatus) Covered() bool { return !c.HasNote && c.CoveredBy != "" }

// CoverRefused reports whether this commit's only push span is claimed by a
// note that does not hold (ADR 0014 row 9; see CoverRefusedBy). It outranks
// every gap state: a push record claims the commit was gated, and calling it
// reattestable, unpushed, unattributable or bypassed would hide that this
// claim exists and that its proof fails.
func (c CommitStatus) CoverRefused() bool {
	return !c.HasNote && !c.Covered() && c.CoverRefusedBy != ""
}

// Unpushed reports whether this commit sits on a branch that was never pushed,
// so the pre-push gate that writes the note never had an opportunity to run.
// See NoRemoteRef.
func (c CommitStatus) Unpushed() bool {
	return !c.HasNote && !c.Covered() && !c.CoverRefused() && !c.Reattestable() && c.NoRemoteRef
}

// Unattributable reports whether this commit's status cannot be determined from
// what this machine can rely on: the provenance around it predates push spans
// (PreSpanProvenance), or, with no trust anchor, its tree was gated only under
// a key this machine does not trust (UntrustedSourceFrom, #485).
func (c CommitStatus) Unattributable() bool {
	return !c.HasNote && !c.Covered() && !c.CoverRefused() && !c.Reattestable() && !c.Unpushed() && c.unattributableReason()
}

func (c CommitStatus) unattributableReason() bool {
	return c.PreSpanProvenance || (c.UntrustedSourceFrom != "" && !c.SignersJudged)
}

// GatedUntrusted reports ADR 0014 row 12: under a trust anchor, a gap whose
// exact tree was gated only under a key outside the anchor. The anchor says
// which signers count, and none of them gated it, so it is unverified. It is
// not a bypass: a gate did run on the content.
func (c CommitStatus) GatedUntrusted() bool {
	return !c.HasNote && !c.Covered() && !c.CoverRefused() && !c.Reattestable() && !c.Unpushed() &&
		!c.PreSpanProvenance && c.UntrustedSourceFrom != "" && c.SignersJudged
}

// Bypassed reports whether this commit demonstrably went round the gate: no
// note, no covering push span, no tree-identical validated commit to recover
// from, and provenance recent enough that a span WOULD have been recorded had
// the commit been part of a gated push.
//
// This is the number that should trigger an intervention, so it excludes every
// case that looks like a gap and is not. Counting any of them inflates it, and a
// metric that overstates the problem gets dismissed as noisy — which costs more
// than not having one. The last exclusion is the subtlest: a gap can only be
// called a bypass if the absence of a span is EVIDENCE, and it is only evidence
// once warden was capable of writing one — and had the chance.
func (c CommitStatus) Bypassed() bool {
	return !c.HasNote && !c.Covered() && !c.CoverRefused() && !c.Reattestable() && !c.Unpushed() &&
		!c.PreSpanProvenance && c.UntrustedSourceFrom == ""
}

// NewCommitStatus classifies a commit from its metadata and optional note.
// A nil note means no provenance exists — the commit is unverified (a
// --no-verify push or one made outside Warden).
func NewCommitStatus(sha, author, date, subject string, note *RunRecord) CommitStatus {
	cs := CommitStatus{SHA: sha, Author: author, Date: date, Subject: subject}
	if note == nil {
		return cs
	}
	cs.HasNote = true
	cs.RunID = note.RunID
	cs.Steps = note.StepsRun
	// "Intact" now requires the note to actually attest THIS commit — an intact
	// but unbound or transplanted note (or a hand-forged `{}`) no longer counts.
	//
	// A signature that is present must also verify (ADR 0014 §2): a note
	// edited after it was signed is a defect, as `warden verify` reads it.
	cs.NoteDefect = note.NoteDefect(sha)
	cs.ChainIntact = cs.NoteDefect == ""
	cs.Integrity = note.Integrity()
	if !cs.ChainIntact {
		return cs
	}
	cs.MarkAffected(note)
	return cs
}

// AdoptionRoot is the adoption point of a branch whose first commit is already
// under the gate: `warden init` ran before the repository had a commit, or — on
// a clone with no recorded point — the root commit carries a note. There is no
// earlier commit to name, and none is excluded: the audit covers the branch
// from its first commit on.
//
// Recording the first commit instead would be off by one in the direction that
// matters. An adoption point is exclusive — it is the last commit that predates
// the gate — so it would put the one commit made under the gate outside the
// audit, where a bypass of it could never be reported.
//
// Every other adoption point is a full commit SHA, which this cannot be, so the
// two are never confused. It is not a revision: a caller must branch on it
// rather than hand it to git, where a ref that happened to be called "root"
// would resolve.
const AdoptionRoot = "root"

// AnchorSource names where a report's trust anchor came from (ADR 0014 §1).
type AnchorSource string

const (
	// AnchorNone: no roster at the tip and no pins. Signers are not judged.
	AnchorNone AnchorSource = "none"
	// AnchorRoster: trusted_keys as committed at the audited branch's tip.
	AnchorRoster AnchorSource = "roster"
	// AnchorPins: keys given out of band (doctor --key); they replace the
	// roster, as in verify.
	AnchorPins AnchorSource = "pins"
)

// TrustAnchor is the set of keys a report judged signers against (ADR 0014
// §1). This machine's key is never part of it: in CI that key is the
// runner's, and it would vouch for itself.
type TrustAnchor struct {
	Source AnchorSource
	Keys   []string
	// Retired are roster keys that may vouch only up to a commit (§3).
	Retired []RetiredKey
	// At is the commit the roster was read at; empty for pins.
	At string
}

// Judges reports whether signers are judged at all.
func (a TrustAnchor) Judges() bool {
	return a.Source != AnchorNone && a.Source != "" && (len(a.Keys) > 0 || len(a.Retired) > 0)
}

// Name is the anchor as reports name it (ADR 0014 §7): "roster", "pins" or
// "none". An anchor that judges nobody is "none", whatever its source says.
func (a TrustAnchor) Name() string {
	if !a.Judges() {
		return string(AnchorNone)
	}
	return string(a.Source)
}

// Noun names the anchor in a refusal: "roster" or "pinned keys".
func (a TrustAnchor) Noun() string {
	if a.Source == AnchorPins {
		return "pinned keys"
	}
	return "roster"
}

// AuditReport summarizes provenance for a branch since adoption (§9).
type AuditReport struct {
	// Anchor is what signers were judged against (ADR 0014 §1).
	Anchor TrustAnchor
	// Adoption is the commit the audit starts after, or AdoptionRoot.
	Adoption string
	Branch   string
	// NeverPushed is true when the branch has no remote-tracking ref, so nothing
	// on it has ever reached the pre-push gate. Reported at the branch level as
	// well as per-commit because it is a fact about the branch, and a reader
	// seeing every commit marked unpushed deserves the one-line reason.
	NeverPushed bool
	Commits     []CommitStatus
}

// Tally is an audit's commit counts, one bucket per state the commit-state
// partition distinguishes.
//
// Verified, Covered, NotRechecked, Affected, Unverified and Unknown account for every commit
// exactly once — Total is their sum. Defective is the one deliberate SUBSET: it names
// why a commit is unverified, so it is counted inside Unverified rather than
// beside it.
type Tally struct {
	// Verified: carries a note that ATTESTS the commit.
	Verified int
	// Covered: no note of its own, but a gated push span published it. warden
	// validates one tree per run and vouches for the span, so this is the normal
	// state of every commit below the tip of a multi-commit push — not a gap.
	Covered int
	// Defective: carries a note that does NOT attest it — unbound, chain broken,
	// or empty. A subset of Unverified.
	Defective int
	// Unverified: warden had both the ability and the opportunity to vouch for
	// this commit and did not — a defective note, a squash-merge binding gap, or
	// a genuine bypass. This is the number an exit code should gate on.
	Unverified int
	// NotRechecked: carries an intact re-attestation whose relocated run had
	// commit-scoped steps that were not re-run on this commit (ADR 0011).
	// Neither verified (`warden verify` refuses it; the fix is to run the gate
	// on the commit) nor a gap.
	NotRechecked int
	// Affected: gated by an affected-scope run, through its own note or a
	// push span — per-workspace checks ran only for the workspaces the change
	// affected. Neither verified (`warden verify` refuses such a note by
	// default) nor a gap: it is counted in neither Verified nor Unverified.
	Affected int
	// Unknown: warden makes no claim, because it was never in a position to.
	// A branch that was never pushed never reached the gate that writes notes;
	// provenance older than push spans cannot say whether a gap was an
	// intermediate commit or a bypass. Calling either unverified asserts more
	// than the data supports.
	Unknown int
}

// Total is the number of commits tallied.
func (t Tally) Total() int {
	return t.Verified + t.Covered + t.NotRechecked + t.Affected + t.Unverified + t.Unknown
}

// Counts tallies commits by whether their provenance actually stands up.
//
// It switches on the SAME predicates as the commit-state partition above rather
// than re-deriving from HasNote, which is what let the two disagree. Counts used
// to bucket every note-less commit as unverified, so a span-covered commit —
// which doctor prints "✓ (covered by the gated push …)" — was simultaneously
// reported as unverified in the summary line and gated on by doctor's exit code.
// An ordinary three-commit PR (commit, commit, commit, push) therefore printed
// all ✓ and exited 1. The same held for a branch that was never pushed, one line
// after doctor prints "These are not bypasses".
//
// Unverified still deliberately INCLUDES defective, so it stays "warden should
// have been able to vouch for this and cannot": a repo whose notes no longer
// attest anything is precisely a repo that should be flagged.
func (r AuditReport) Counts() Tally {
	var t Tally
	for i := range r.Commits {
		c := &r.Commits[i]
		switch {
		case c.HasNote && c.ChainIntact && c.SignerRefused != "":
			// Row 3 precedes every other note state: under an anchor, a
			// note from an unanchored signer is first of all untrusted.
			t.Unverified++
		case c.HasNote && c.ChainIntact && len(c.RecheckRefused) > 0:
			t.Unverified++
		case c.HasNote && c.ChainIntact && len(c.NotRechecked) > 0:
			t.NotRechecked++
		case c.HasNote && c.ChainIntact && c.Affected:
			t.Affected++
		case c.HasNote && c.ChainIntact:
			t.Verified++
		case c.HasNote:
			t.Defective++
			t.Unverified++
		case c.Covered() && len(c.NotRechecked) > 0:
			t.NotRechecked++
		case c.Covered() && c.Affected:
			t.Affected++
		case c.Covered():
			t.Covered++
		case c.Unpushed(), c.Unattributable():
			t.Unknown++
		default: // CoverRefused, Reattestable, GatedUntrusted or Bypassed: unverified
			t.Unverified++
		}
	}
	return t
}

// Reattestable returns the un-noted commits a validated tree-identical commit
// can vouch for, oldest first — the recoverable share of the unverified count.
func (r AuditReport) Reattestable() []CommitStatus {
	var out []CommitStatus
	for i := range r.Commits {
		if r.Commits[i].Reattestable() {
			out = append(out, r.Commits[i])
		}
	}
	return out
}
