# ADR 0014 — doctor judges signers once a roster or pins exist

- Status: **Proposed**
- Date: 2026-12-21
- Issue: #489 (a follow-up from the #488 review of #485)

## Context

`warden doctor` calls a commit verified when its note attests it: the chain
is intact, the evidence is present, and the note is bound to the commit. It
never asks who signed the note. #485's reproducer shows this: a commit signed
by a key the observing machine does not trust counts as `verified: 1`.

#488 (#485) made a second case visible. A squash whose identical tree was
gated and signed, but under a key this machine does not trust, used to read
as a bypass. It now reads as **unattributable**: the content was gated, but
nothing this machine trusts says so. Unattributable is counted under
`Unknown`, and `doctor --ci` exits with drift (3) only on `Unverified`. So a
commit that failed `--ci` before #488 now passes it.

Neither case is new. Doctor has never judged signers. But `--ci` is the check
`docs/ci-provenance-gate.md` tells repositories to run on their base branch.
A repository that has committed a `trusted_keys` roster has said which
signers count, and doctor ignores that.

Two existing rules settle most of the design:

1. **Opting in.** A repository opts into judging signers by committing a
   roster. `verify` and `verify --range` escalate to trusted-signed when
   `trusted_keys` is non-empty (`config.go`). `reattest` judges signers only
   under a roster (`noteHoldsUnderRoster`): a repository without one "has not
   opted into judging signers". With no roster and no pins, doctor has no
   anchor to judge against, and refusing every note would be a false alarm
   on every repository that never set one up.
2. **One fact, one classification.** Doctor's text, the tally, `audit`,
   `evidence`, `fleet`, `axi` and the exit code read the same partition.
   They drifted apart before: a three-commit PR printed all ✓ and still
   exited 1. Making only the `--ci` exit code trust-aware would bring that
   back. The tally would say verified while CI said drift.

## Decision

### 1. Trust-aware when, and only when, an anchor exists

Doctor judges signers when it has a trust anchor:

- **pins**: a new `doctor --key FP` (repeatable), the same out-of-band
  anchor `verify --key` takes. Pins replace the roster, as in `verify`.
- otherwise **the roster**: `trusted_keys` as committed at the audited
  branch's tip, resolved through `extends:` (`TrustedKeysAt`).

With neither, doctor behaves exactly as it does today, and its output says
that signers were not judged (§4).

The anchor is the roster or the pins and nothing else. Unlike
`reattestTrustSet`, it does **not** add this machine's own key. That key is
in reattest's set only so that reattest terminates; it is not evidence that
anyone else trusts it. In CI that key is the runner's, and it would otherwise
vouch for itself.

### 2. What changes under an anchor

| commit | today | under an anchor |
|---|---|---|
| note attests it, signed by an anchored key | verified | verified |
| note attests it, a re-attestation whose carried original holds under the anchor (`carriedOriginalHolds`) | verified | verified |
| note attests it, unsigned or signed by any other key | verified | **unverified**: `signed by a key outside the roster (FP)` or `unsigned` |
| no note; tree gated under an anchored key | reattestable | reattestable |
| no note; tree gated only under an unanchored key (#485) | unattributable | **unverified, gated under an untrusted key** |
| no note; nothing gated the tree | bypassed | bypassed |

The new reason is a `NoteDefect`-style string on the commit
(`UntrustedSigner`, which #488 already adds for the gap case). It is counted
in `Unverified` and not in `Defective`: the note is intact, only its signer
is not one the repository named.

The #485 gap moves from Unknown to Unverified only under an anchor. Without
one, it stays unattributable as #488 has it: this machine has no basis for
calling it a gap.

### 3. The roster comes from the branch tip, and that is a weaker anchor

`verify --range` reads the roster from the range's base, because a PR must
not be able to add its own key and certify itself. Doctor audits a branch
after the fact, usually `main`, and has no base. The roster at the tip is the
reviewed configuration of that branch. A commit that adds a key to the
roster still has to be reviewed and merged, but from then on doctor trusts
that key for the branch's whole history, including commits signed before the
key was added.

This ADR accepts that. Doctor is an audit, not the gate. Two things stop
silent self-certification: the gate (`verify --range`) still reads the
roster from the base, and the key a commit adds is visible in a reviewed
diff. Anyone who needs an anchor the branch cannot change passes
`--key` pins.

### 4. Doctor says which mode it ran in

The summary names the anchor, for example `signers judged against the
roster at <tip> (3 keys)` or `against 1 pinned key`. With no anchor it says
`signers not judged: no trusted_keys roster and no --key`. That way a green
`--ci` run can't be read as a trust check it never made.

`audit --format json` and `axi` carry the same information as `trust_anchor`:
`roster`, `pins` or `none`.

### 5. Every reader of the partition follows

`audit`, `evidence` (exception reasons), `fleet` and `axi` read the new
state from the same `CommitStatus`. `TestCommitStates_Partition` gains the
anchored cases, and a golden-fleet scenario builds a repository with a
roster and a commit signed outside it, so the right answer exists
independently of what warden computes.

## Consequences

- **Behaviour change for repositories with a roster.** Their `doctor --ci`
  starts failing on commits whose notes were signed by keys outside it. That
  is the point, but it reaches commits merged long ago. The CHANGELOG entry
  says so and names the fix: add the key to the roster in a reviewed diff,
  re-gate the commit, or pass `--key`.
- **No change for repositories without a roster**, except the summary line
  that says signers were not judged.
- `doctor` gains `--key`, so its CLI surface grows by one flag.
- An older warden ignores the roster in doctor. That is safe, because it only
  reports more as verified, which is what it does today.

## Alternatives considered

- **Make only `--ci`'s exit code trust-aware.** This is the smallest change,
  and the one the issue names. It is rejected because the summary and the
  exit code would then disagree about the same commit, which is the "two
  classifications of one fact" defect this codebase has already shipped once.
- **Trust this machine's key too, as reattest does.** Rejected for §1's
  reason: in CI it lets the runner's key vouch for itself.
- **Judge signers always, with no anchor meaning "trust nothing".** Rejected
  because every repository without a roster would fail every commit, and
  that is noise, not evidence.
- **Read the roster from the adoption commit instead of the tip.** That
  anchor is immutable, but a repository that adopts warden before it writes
  a roster would have none forever. Pins already cover the case where an
  immutable anchor is needed.

## Open question for the owner

Should a roster turn on signer judging in doctor by default (this ADR), or
only when asked (`doctor --trusted`)? Default-on matches `verify`, and it
means `--ci` loses no coverage after #488. Opt-in breaks no repository with a
roster, but leaves the #488 gap open until each repository asks for it.
