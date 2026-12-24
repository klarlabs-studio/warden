# ADR 0018 — Hybrid Ed25519 + ML-DSA signatures for notes and attestations

- Status: **Accepted (owner, 2026-12-23)**: option B, not now. Revisit at
  the first of the triggers under the recommendation, 2027-06-30 at the latest.
- Date: 2026-12-23
- Issue: #481

## Context

warden's notes, and the attestations kiln and rollops verify, are signed
with Ed25519 only (#481). A quantum computer that breaks Ed25519 would let
anyone sign as any key **from that day on**. A signature cannot be harvested
now and broken later the way encrypted data can. A hybrid signature protects
only once verifiers **require** it for a signer. A hybrid signature that
nothing requires adds nothing.

Facts on 2026-12-23:

| | |
|---|---|
| `crypto/mldsa` | in Go 1.27 (go1.27.5 is current) |
| warden, kiln, rollops | `go 1.26.3`, `go 1.26.0`, `go 1.26.6`, none on 1.27 |
| cosign ML-DSA | not released (sigstore/cosign#5269 open), so image signatures cannot follow |
| An unknown `algorithm` in a note | verifies false, so an older warden fails closed on a new scheme |
| A signer moving to a new key | already supported: `retired_keys` with `last_signed` |
| The `ssh` signer (SSHSIG) | has no post-quantum algorithm |

## Options

**A. Build it now.** As #481 proposes: move to Go 1.27 in three
repositories, release the verifiers, then turn on signing, then require it.
- For: the protection exists before anyone needs it.
- Against: weeks of work across three repositories, and every note grows by
  about 7 KB (ML-DSA-65 public key and signature, base64). It protects
  nothing until rosters require hybrid keys. Images stay Ed25519 until
  cosign moves.

**B. Not now: record the design, set triggers.** No code. The design below
makes the change a short step when a trigger fires.
- For: no cost today, and every trigger makes the work cheaper or
  necessary.
- Against: if Ed25519 broke before then, notes would be forgeable until the
  rollout was done. That is weeks, not a configuration change.

**C. ML-DSA only, without Ed25519.**
- Against: it loses the classical guarantee if ML-DSA or its implementation
  proves weak, and saves only about 100 bytes.

**D. SLH-DSA (hash-based).**
- Against: signatures of 8 KB and more, for the same purpose.

## Recommendation: B

The cost of A is real today. Its protection starts only when rosters
require it, and the threat is not one that waiting makes worse for notes
written now. Revisit when any one of these happens:

1. cosign releases ML-DSA, so notes and images can move together.
2. warden, kiln and rollops are on Go 1.27 for other reasons.
3. A customer, contract or regulation requires post-quantum signatures,
   with a date.
4. Credible evidence that the time to a quantum computer that breaks
   Ed25519 has shortened.
5. **2027-06-30** at the latest.

## The design, for when a trigger fires

- **Scheme:** a new `algorithm` value, `ed25519+mldsa65`, with one composite
  public key and two signatures over the same payload. The payload includes
  the algorithm and the composite key, so neither signature can be lifted
  into an Ed25519-only record. It verifies only if **both** verify.
- **Parameter set:** ML-DSA-65, unless a requirement names ML-DSA-87.
  Measure the notes ref's growth on the largest repository first.
- **Key identity:** a fingerprint format of its own, with a distinct prefix.
  A signer moves to hybrid by rotation: the old key goes into
  `retired_keys`.
- **Required:** a roster entry for a hybrid key refuses Ed25519-only notes
  from that signer.
- **`ssh` signer:** kept for local use, refused for gate notes where the
  roster requires hybrid.
- **DSSE (kiln, rollops):** both signatures in `signatures[]`, and a
  verifier rule of "all of these key types", not "any valid signature".
  Each repository decides in its own.
- **Rollout:** Go 1.27 (with golangci-lint in the same commit), then
  verifiers, then signing, then requiring, per repository by the owner. The
  nox feed and `registry/trust` follow in nox, and images when cosign
  allows.
- **Not covered:** existing Ed25519-only notes stay forgeable for the
  commits they cover once Ed25519 breaks. `retired_keys` keeps a forgery to
  that history. Re-attesting history is a separate decision.

## Decision record

- 2026-12-23: Proposed, recommending B.
- 2026-12-23: Accepted (owner, 2026-12-23): option B, not now.
