package domain

// VerifyReason is why a single commit failed a range provenance gate, or the
// empty string when it passed. It is a domain value: the classification is a
// property of the commit-plus-note, independent of how a gate reports it.
type VerifyReason string

const (
	// ReasonOK is the zero value — the commit carries trustworthy provenance to
	// the depth the gate required.
	ReasonOK       VerifyReason = ""
	ReasonExternal VerifyReason = "external-policy"
	// ReasonMissing: no refs/notes/warden record exists for the commit (a
	// --no-verify push, an uninstalled hook, or a commit made outside warden).
	ReasonMissing VerifyReason = "missing"
	// ReasonBrokenChain: a note exists but does not Attest this commit — its
	// evidence chain is broken, it is empty, or it was transplanted from another
	// commit. This is the tampering case the leaky doctor gate lets through.
	ReasonBrokenChain VerifyReason = "broken-chain"
	// ReasonNewerFormat: a note exists in a format of a later warden, which this
	// one cannot judge.
	ReasonNewerFormat VerifyReason = "newer-format"
	// ReasonUnsigned: the gate required a valid signature (--require-signed or
	// --key) but the note is unsigned or its signature does not verify.
	ReasonUnsigned VerifyReason = "unsigned"
	// ReasonUntrusted: the signature verifies but was made by a key outside the
	// pinned trusted set (--key).
	ReasonUntrusted VerifyReason = "untrusted"
	// ReasonUnreadable: a note EXISTS for the commit but could not be decoded —
	// malformed JSON, most often from a hand-edit or from `git notes merge`,
	// whose cat_sort_uniq strategy concatenates two records into one blob.
	//
	// Kept distinct from ReasonMissing because the two need opposite fixes and
	// the wrong one wastes real time: a missing note is recovered by committing
	// through the gate again or by `reattest`, while an unreadable one means the
	// blob must be restored — re-committing will not touch it. Reporting the
	// corrupt case as "missing" sends the reader to `--no-verify` and hook
	// configuration, neither of which is involved. (#195)
	ReasonUnreadable VerifyReason = "unreadable"
	// ReasonForgeAuthored: no note, AND the commit object carries a verified
	// signature from a pinned forge key — the forge created this commit, so no
	// developer machine was ever in its path and no local gate could have run.
	//
	// A FAILING reason by default, and named separately because ReasonMissing
	// tells the reader "pushed with --no-verify, or made outside warden": two
	// developer-bypass causes, both wrong here, and an accusation aimed at
	// whoever opened the Dependabot PR. What a gate does about this commit is a
	// policy question (ForgePolicy); what it CALLS the commit is not.
	ReasonForgeAuthored VerifyReason = "forge-authored"
	// ReasonProfile: the note passed every provenance check the gate makes, but
	// its signed observations do not conform to a minimum compliance profile in
	// force for the range (the base ref's `profile:`, or --min-profile). The
	// verdict's ProfileFailures name each clause that did not hold.
	ReasonProfile VerifyReason = "profile"
	// ReasonReferenceSteps: the note did not run a step the target branch's
	// policy runs for the same change, and the caller asked for that to fail
	// (--require-reference-steps, ADR 0020).
	ReasonReferenceSteps VerifyReason = "reference-steps"
	// ReasonReferenceUnavailable: no comparison with the target branch's
	// policy could be made (a reference config that does not load, no merge
	// base), and the caller required reference steps (ADR 0020).
	ReasonReferenceUnavailable VerifyReason = "reference-unavailable"
	// ReasonAffectedScope: the note passed every provenance check the gate
	// makes, but it attests an AFFECTED-scope run — per-workspace checks ran
	// only for the workspaces a change affected (design 0006). That is a
	// weaker claim than a full run, so the gate refuses it by default. A
	// commit covered only by such a note's push span inherits the refusal:
	// a covering note must pass the gate itself.
	ReasonAffectedScope VerifyReason = "affected-scope"
	// ReasonNotRechecked: the note re-attests a tree-identical commit's run
	// whose gate had commit-scoped steps (ADR 0011). Those verdicts were never
	// reached for this commit, so the note proves nothing about it. The fix is
	// to run the gate on this commit.
	ReasonNotRechecked VerifyReason = "not-rechecked"
	// ReasonRecheckRefused: the note is a rechecked re-attestation (ADR
	// 0013) that does not hold: NotRecheckedWhy names every condition it
	// failed, recomputed by the verifier. It proves nothing about the commit.
	ReasonRecheckRefused VerifyReason = "recheck-refused"
)

// CommitVerdict is one commit's provenance outcome in a range gate. Reason is
// ReasonOK ("") when the commit passed.
type CommitVerdict struct {
	SHA    string       `json:"sha"`
	Reason VerifyReason `json:"reason,omitempty"`
	// CoveredBy names the commit whose signed push-span vouches for this one,
	// when it carries no note of its own. It records HOW the commit passed —
	// covered by a gated push rather than individually attested — so an auditor
	// reading the gate can tell the two apart instead of seeing an
	// undifferentiated green. With ReasonAffectedScope it names the covering
	// note that was refused for its scope: the commit was published by a gated
	// push, but that push's check was partial.
	CoveredBy string `json:"covered_by,omitempty"`
	// ForgeSigner names the pinned forge key whose verified signature let this
	// commit pass without a note, when ForgeAccept is in force. Recorded for the
	// same reason as CoveredBy: HOW a commit passed is part of the verdict. A
	// green range containing forge-accepted commits asserts strictly less than
	// one where every commit was gated, and an auditor must be able to see the
	// difference rather than reading an undifferentiated pass.
	ForgeSigner string `json:"forge_signer,omitempty"`
	// NotRechecked names, with ReasonNotRechecked, the commit-scoped steps the
	// re-attestation did not re-run on this commit.
	NotRechecked []StepName `json:"not_rechecked,omitempty"`
	// Carried are the steps a re-checked note that holds takes from its
	// original. Set only after both notes were verified.
	Carried []StepName `json:"-"`
	// NotRecheckedWhy says why a step declared tree_safe is in NotRechecked.
	NotRecheckedWhy []string `json:"not_rechecked_why,omitempty"`
	// ProfileFailures lists, for ReasonProfile, each profile clause the note
	// failed, as "profile <name@version>: <clause>: <reason>".
	ProfileFailures []string `json:"profile_failures,omitempty"`
	// ProfileUnchecked marks a commit that passed while a minimum profile was in
	// force without being checked against it: a forge-accepted commit has no
	// warden record whose observations could be recomputed. Its pass rests on
	// forge.accept_authored in the base config, not on the profile.
	ProfileUnchecked bool `json:"profile_unchecked,omitempty"`
	// ReferenceMissing are the steps the range's BASE policy runs for this
	// commit's change that its note did not (ADR 0020); ReferenceExtra the
	// note's steps the BASE policy does not have. A report unless the gate
	// requires reference steps. ReferenceError says why no comparison was
	// made.
	ReferenceMissing []StepName `json:"steps_missing_from_reference,omitempty"`
	ReferenceSkipped []StepName `json:"steps_listed_but_skipped,omitempty"`
	// ReferenceAdvisory are those of ReferenceMissing that ran as advisory.
	ReferenceAdvisory []StepName `json:"steps_listed_but_advisory,omitempty"`
	// ReferenceOtherPlatform are those of ReferenceMissing with no run on the
	// platform the reference counts them on.
	ReferenceOtherPlatform []StepName `json:"reference_other_platform,omitempty"`
	ReferenceExtra         []StepName `json:"steps_not_in_reference,omitempty"`
	// ReferenceUnlisted are the checks BASE lists for a release or a schedule
	// that the commit no longer lists there.
	ReferenceUnlisted []ElsewhereStep `json:"lane_steps_missing_from_reference,omitempty"`
	// ReferenceReplatformed are those both list, on different platforms.
	ReferenceReplatformed []LanePlatform `json:"lane_steps_on_other_platform,omitempty"`
	ReferenceError        string         `json:"reference_error,omitempty"`
	// ReferenceOutcomesRecorded is set when the commit was compared with
	// BASE: false when its note records no step outcomes, so it was compared
	// by step name only.
	ReferenceOutcomesRecorded *bool `json:"reference_outcomes_recorded,omitempty"`
}

// OK reports whether the commit passed the gate.
func (v CommitVerdict) OK() bool { return v.Reason == ReasonOK }
