# ADR 0023 — The note is a signed in-toto statement

- Status: **Accepted** (owner, 2026-12-26)
- Date: 2026-12-26
- Issues: #545, #550

## Context

A note is warden's own JSON, signed over warden's own encoding of it. It can be
checked without warden (#560), but a reader has to rebuild those bytes exactly.
Facts a careful reader needs are missing or sit outside the signature: whether a
step was skipped, the tree, the policy, the platform and the programs used.

Each new signed field makes every older warden refuse the note. So the format
should change once, not field by field.

## Decision

1. **The note itself becomes a DSSE envelope with an in-toto `Statement/v1`.** It
   is not a second object beside the note: two signed objects for one run can
   disagree, and each reader would need a rule for which one counts.
2. **One signature covers everything,** the times and the tree included.
3. **A JSON Schema defines the content,** and a reader refuses what it does not
   know. Only `details` may grow, and nothing in it changes a verdict.
4. **Any tool may produce it.** A note names the tool that ran the steps and
   signed; nothing requires that to be warden. warden owns the format's name and
   its versions, no more. A reader decides by the keys it pinned.
5. **The predicate type is new:** `provenance/v2`. in-toto's `test-result` has no
   place for a partial scope, a skipped step or a policy. SLSA's summary carries
   a verdict without what it rests on.
6. **No verdict about the note's own signature is in the note.** A reader finds
   that out itself. For the same reason `reference` lists what a branch requires,
   not whether it was met.
7. **An advisory step satisfies no requirement,** because it may have failed.
8. **Test vectors are part of the format.** warden and every other reader run the
   same files.
9. **A re-attested note carries its original whole,** one level deep, and lists
   only what ran again. Nothing is copied out of the original, so nothing can
   differ from it.
10. **Readers first, writers last.** The schema and the vectors come first, then a
   warden that accepts format 2, then one that writes it. Format 1 notes stay
   valid and are never rewritten.

## Consequences

- Every warden from before the reading release refuses a format 2 note, with or
  without a key. Since 0.55.0 it says "newer format; upgrade warden" and keeps
  the note. All verifiers must be upgraded before the first writer.
- A squash merge made by a forge has no note of its own gate. warden invents
  none; a reader can compare the tree with that of the merged branch's note.
- warden reads two formats for good.
- The step outcomes of #550 come with format 2 instead of as a new signed field
  in format 1.
