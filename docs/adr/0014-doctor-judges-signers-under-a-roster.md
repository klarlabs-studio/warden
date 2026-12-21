# ADR 0014 — doctor judges signers once a roster or pins exist

- Status: **Proposed**
- Date: 2026-12-21 (amended the same day for the #490 review)
- Issue: #489 (a follow-up from the #488 review of #485). Depends on #488.

## Context

`warden doctor` calls a commit verified when its note attests it
(`RunRecord.Attests`: an intact, non-empty evidence chain bound to the
commit). It never checks the signature and never asks who signed. #485's
reproducer shows the result: a commit signed by a key the observing machine
does not trust counts as `verified: 1`. A note whose signature does not
verify also counts as verified, because nothing looks at the signature.

#488 (#485) makes a second case visible. A squash whose identical tree was
gated and signed, but under a key this machine does not trust, used to read
as a bypass. It now reads as **unattributable**: the content was gated, but
nothing this machine trusts says so. Unattributable is counted under
`Unknown`, and `doctor --ci` exits with drift (3) only on `Unverified`. So a
commit that failed `--ci` before #488 passes it after.

Neither case is new, since doctor has never judged signers. But `--ci` is
the check `docs/ci-provenance-gate.md` tells repositories to run on their
base branch. A repository that has committed a `trusted_keys` roster has
said which signers count, and doctor ignores that.

Two existing rules shape the design:

1. **Opting in.** A repository opts into judging signers by committing a
   roster. `verify` and `verify --range` escalate to trusted-signed when
   `trusted_keys` is non-empty (`config.go`). `reattest` judges signers only
   under a roster (`noteHoldsUnderRoster`).
2. **One fact, one classification.** Doctor's text, the tally, `audit`,
   `evidence`, `fleet`, `axi` and the exit code read the same partition.
   They drifted apart once: a three-commit PR printed all ✓ and exited 1.
   Making only `--ci`'s exit code trust-aware would bring that back.

## Decision

### 1. The anchor, and what it means to be signed by it

Doctor judges signers when it has a **trust anchor**:

- **pins**: a new `doctor --key FP` (repeatable), the same out-of-band
  anchor `verify --key` takes. Pins replace the roster, as in `verify`.
- otherwise **the roster**: `trusted_keys` and `retired_keys` (§3) as
  committed at the audited branch's tip, resolved through `extends:`
  (`TrustedKeysAt`).

The anchor is the roster or the pins and nothing else. It does **not** add
this machine's key the way `reattestTrustSet` does (§6 explains why).

**Signed by an anchored key** means both of these hold:

- `rec.VerifySignature()`: the signature verifies over the signing payload
  with the public key the note carries;
- `SignedByAny(anchor)`: that public key is one the anchor names.

`SignedByAny` alone compares fingerprints. A note can carry an anchored
public key next to a signature that does not verify, and a fingerprint match
would accept it. Every trust decision in this ADR uses the pair, as
`treeEqualSource` and `noteHoldsUnderRoster` already do. Implementation adds
one domain predicate, `rec.SignedValidlyByAny(keys)`, and uses it
everywhere, so the pair cannot come apart at one call site.

### 2. No anchor: signers are not judged, but bad signatures are

Without an anchor, doctor still has nothing to judge *who* signed against.
It does, however, start rejecting a signature that is **present and does not
verify**. That is not a trust question. It is evidence that the payload was
changed after signing, or that the note is forged, and no anchor is needed
to see it. Such a note is **Defective** with the reason `signature does not
verify`, which also puts it in Unverified, as a broken chain is today.

An **unsigned** note stays verified without an anchor, exactly as today: an
unsigned note makes no claim about a signer, so there is nothing to refuse.

This is the one change that also reaches repositories without a roster. It
must be measured before it ships: run doctor with the check on every adopted
repository in the fleet and count the notes it turns Defective. A non-zero
count is either a real finding or a signing-payload incompatibility between
warden versions, and the second has to be fixed before this lands.

### 3. Rotation and removal: `retired_keys`

If a key leaves `trusted_keys` at the tip, every note it ever signed turns
Unverified, and `--ci` stays red until each of those commits is re-gated.
That is right for a compromised key and wrong for a routine rotation, such
as the pending kiln#272 key rotation. The roster therefore gets a second
list:

```yaml
trusted_keys:
  - <new fingerprint>
retired_keys:
  - key: <old fingerprint>
    last_signed: <commit SHA>   # the last commit this key may vouch for
```

A note signed validly (§1) by a retired key counts as anchored **only on
commits that are `last_signed` or one of its ancestors**. On any later
commit it is untrusted. The bound is commit ancestry, not a timestamp:
the note's own time is written by the key being judged, and a key could
backdate it. Ancestry is fixed by the branch's history.

The two ways a key leaves the roster:

| change | effect on history | use when |
|---|---|---|
| move it to `retired_keys` with `last_signed` | notes on commits up to `last_signed` stay verified; later ones are refused | routine rotation: the key is retired, not suspected |
| delete it outright | every note it signed is refused | revocation: the key is, or may be, compromised |

Residual risk: notes are added outside commit history, so a retired key
that leaks later could sign a new note for an old commit that had none
(turning a bypass into "verified"). Moving the key from `retired_keys` to
deleted closes that, at the cost the table names. The ADR documents this in
the rotation guide; it does not try to anchor notes in time.

**Rollout:** `retired_keys` is a new configuration field, and an older
warden refuses an unknown field. A repository can only commit it after its
verifiers and gates run the warden that understands it: release first,
config second.

### 4. The partition under an anchor

The table lists every state in **precedence order**: a commit takes the
first row that matches. For commits with a note, the signer check comes
before every other note state. If the note's signer is not anchored, nothing
else in the note is evidence. A not-rechecked or affected-scope note from an
untrusted key is first of all untrusted.

| # | commit | today | under an anchor | bucket |
|---|---|---|---|---|
| 1 | note, chain broken / unbound / empty | defective | defective | Unverified (+Defective) |
| 2 | note, signature present and invalid | **verified** | defective: `signature does not verify` (also without an anchor, §2) | Unverified (+Defective) |
| 3 | note, intact, unsigned or signed outside the anchor; a re-attestation whose carried original does not hold under the anchor either | verified, or its rows 4–6 state | **unverified: `signed by a key outside the roster (FP)`** or `unsigned` | Unverified |
| 4 | note, intact, anchored, rechecked (ADR 0013) and refused | recheck-refused | recheck-refused, judged against the anchor (not `nil`) | Unverified |
| 5 | note, intact, anchored, not re-checked (ADR 0011) | not-rechecked | not-rechecked | NotRechecked |
| 6 | note, intact, anchored, affected scope | affected | affected | Affected |
| 7 | note, intact, anchored (or a re-attestation whose carried original holds, `carriedOriginalHolds`) | verified | verified | Verified |
| 8 | no note, in the span of a covering note that is anchored, with rows 5 and 6 inherited from it as today | covered / not-rechecked / affected | unchanged | Covered / NotRechecked / Affected |
| 9 | no note, in the span of a covering note that fails row 2 or row 3 | covered | **unverified: `covered by <tip>, whose note is signed outside the roster`** | Unverified |
| 10 | no note, never pushed / pre-span provenance | unpushed / unattributable | unchanged | Unknown |
| 11 | no note; tree gated under an anchored key | reattestable | reattestable | Unverified |
| 12 | no note; tree gated only under an unanchored key (#485) | unattributable | **unverified: `tree gated at X by untrusted key S`** | Unverified |
| 13 | no note; nothing gated the tree | bypassed | bypassed | Unverified |

Notes on the rows:

- **Row 9.** `markCovered` (doctor.go) checks only `rec.Attests` on the
  covering note. Under an anchor it also applies §1 to it: a span must not
  be a cheaper path to verified than a note is. A covered commit whose
  cover fails gets its own reason. It does not fall through to the gap
  rules, which would call it "bypassed" when it was pushed through the gate.
- **Rows 10 and 12.** Row 12 moves from Unknown to Unverified only under an
  anchor. Without one, it stays unattributable as #488 has it, because the
  machine has no basis for calling it a gap. Row 10 is not about signers and
  does not change.
- **Bucket totals.** Rows 2, 3, 9 and 12 add a bucket only to
  `Unverified`, so `Tally.Total()` still counts each commit once.
  `TestCommitStates_Partition` gains every new row, and the partition
  predicates stay mutually exclusive.

### 5. Fail closed on the anchor; `--require-anchor`

If resolving the roster fails, because `.warden.yaml` or an `extends:` base
at the tip does not parse or cannot be read, doctor exits **1, could not
run**. It never falls back to "signers not judged". A configuration warden
cannot read is not a configuration without a roster.

A reviewed commit that deletes the roster turns judging off without any
error. To guard against that:

- `doctor --require-anchor` exits 1 (could not run) when there is no
  anchor, naming the reason. The `warden-doctor` action gains a matching
  input. It is off by default, so repositories without a roster are not
  broken; a repository that has a roster should turn it on.
- The summary always names the anchor and its source (`signers judged
  against the roster at <tip> (3 trusted, 1 retired)`, `against 2 pinned
  keys`, or `signers not judged: no trusted_keys roster and no --key`). A
  green run can then not be read as a trust check it never made.

### 6. reattest changes to match doctor; doctor does not loosen

Today `reattest` takes its source from `reattestTrustSet()`, which is the
roster plus this machine's key. With this ADR, that can produce a note
doctor refuses. Take a repository whose roster lists only the CI key. A
developer's reattest finds a source signed by their own key (trusted via the
machine-key term) and writes a note carrying it. Doctor judges against the
roster and puts that note in row 3.

**reattest changes. Doctor does not.** Under an anchor, `reattest` (and
#488's doctor gap map, `validatedTrees`) takes sources only from notes
validly signed by the anchor (§1). This machine's key stays in exactly one
place: the check that a re-attestation it already wrote still holds
(`noteHoldsUnderRoster`), which keeps the sweep from rewriting its own notes
forever. Since every source now holds under the anchor, those notes already
pass `carriedOriginalHolds`, and the machine-key term no longer admits
anything doctor refuses. It can be removed if a test shows termination holds
without it.

Doctor is not loosened to trust the machine key. In CI that key is the
runner's, and it would vouch for itself.

Rechecked notes (ADR 0013) are signed by the runner that re-ran the steps.
`verify` already requires that signer to be anchored, so under a roster the
runner's key must be in it. Row 4 judges these notes against the same anchor.

Without an anchor, reattest is unchanged.

### 7. fleet, audit and axi

- **`audit --format json` and `axi`** gain, per report, `trust_anchor`:
  `roster`, `pins` or `none`. They also gain `anchor_keys` (count) and, per
  commit, the reasons from §4 (`untrusted_signer`, plus `signature_invalid`
  as a defect).
- **`fleet`** reports the anchor **per repository** (`trust_anchor` on each
  `fleetRepo`) and counts the repositories with none in the rollup
  (`no_anchor`, listed by name in text output, as `Stalled` is). A
  repository with no anchor is **flagged, not failed**. Not having a roster
  is an opt-out, not a defect, and failing it would turn the fleet check red
  on every repository that never set one up. fleet's exit code stays tied
  to `Bypassed`, unchanged. The new Unverified rows (3, 9, 12) are counted
  in a separate `untrusted` column, not in `bypassed`, since none of them is
  a bypass. fleet takes no `--key`: pins are per repository, and fleet uses
  each repository's own roster.
- **`evidence`** lists rows 2, 3, 9 and 12 as exceptions, with the reason
  and its fix: add the key to the roster, or retire it properly (§3), in a
  reviewed diff; re-gate the commit; or pass `--key`.

### 8. Compatibility, semver, and #488

- **`doctor --ci`'s exit-3 contract changes for repositories with a
  roster.** Commits that passed now return drift: rows 3, 9 and 12. Without
  a roster the contract changes only through §2 (invalid signatures), and
  only if the fleet measurement finds any. warden is pre-1.0, so this ships
  in a **minor** release (the next `v0.N.0`), never a patch. The CHANGELOG
  carries it under **Behaviour change**, naming the fixes above and
  `--require-anchor`.
- **Dependency on #488.** Row 12 and §6's `validatedTrees` change are built
  on #488's `UntrustedSourceFrom` / `UntrustedSigner`. The implementation
  starts after #488 is merged. Until it ships, the gap §Context describes
  stays: under #488 alone, `--ci` does not fail on a row-12 commit. That is
  the accepted interim state.
- **An older warden ignores the anchor in doctor.** That is safe: it only
  reports more as verified, which it already does.
- **`retired_keys`**: release first, config second (§3).

## Consequences

- Repositories with a roster get a `doctor --ci` that means what it says.
  Their first run after the upgrade may be red on old commits signed outside
  the roster. The fix is a reviewed roster change (often `retired_keys`),
  not a code change.
- Key rotation has a supported path that keeps history green. Revocation
  stays possible, and it is loud by design.
- `doctor` gains `--key` and `--require-anchor`. The `warden-doctor` action
  gains a `require-anchor` input. The configuration gains `retired_keys`.
- `reattest` refuses some sources it accepts today: under a roster, a source
  trusted only through this machine's key. Its refusal names the source and
  the fix, as for any untrusted source.

## Alternatives considered

- **Make only `--ci`'s exit code trust-aware.** This is the smallest change,
  and the one the issue names. It is rejected: the summary and the exit code
  would then disagree about one commit (the "two classifications of one
  fact" defect).
- **Trust this machine's key in doctor, as reattest does.** Rejected: in CI
  it lets the runner's key vouch for itself (§6).
- **Judge signers always, with no anchor meaning "trust nothing".**
  Rejected: every repository without a roster would fail every commit.
- **Bound retired keys by time (`valid_until`).** Rejected for §3's reason:
  the time is asserted by the key under judgement. Ancestry cannot be
  backdated.
- **Read the roster from the adoption commit instead of the tip.** That
  anchor is immutable, but a repository that adopts warden before it writes
  a roster would have none forever. Pins already cover the case where an
  immutable anchor is needed.

## Decisions for the owner

1. **Default-on under a roster (proposed), or opt-in `doctor --trusted`?**
   Default-on matches `verify` and closes the `--ci` gap #488 opens. It also
   turns `--ci` red in roster repositories on old commits signed outside the
   roster, until they are retired (§3) or re-gated. Opt-in breaks nothing,
   but leaves that gap open until each repository asks for it.
2. **Is reading the roster at the branch tip acceptable (§5, and the
   paragraph below)?** It is weaker than `verify --range`, which reads the
   base. A reviewed commit can add a key that then vouches for the whole
   history. A reviewed commit that deletes the roster turns judging off;
   `--require-anchor` catches that only where it is turned on. The
   alternative for anyone who needs a fixed anchor is `--key` pins.

The roster at the tip is the reviewed configuration of the audited branch.
Doctor audits a branch after the fact, usually `main`, and has no base to
read from as the range gate does. The gate (`verify --range`) still reads
the roster from the base, so a pull request cannot certify itself at merge.
