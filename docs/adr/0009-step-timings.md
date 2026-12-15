# ADR 0009 — Step timings: metadata beside the record, not inside it

- Status: **Accepted**
- Date: 2026-12-15
- Issue: #432 (Throughput milestone; consumer: klarlabs-studio/kiln#192)

## Context

A gate run prints which step failed, or that it passed, and nothing about how
long anything took. A 20-minute gate cannot be tuned when nobody can say which
step spends the 20 minutes, and Kiln's throughput work (kiln#190) needs to
measure before it changes anything.

The figures have to reach two places: the run's own output, for a person and
for a runner like Kiln, and the provenance note, so a timing stays with the
commit it describes.

The note is the hard part. Every field inside `RunRecord.SigningPayload`
changes the bytes every signature covers. A warden that predates the field
drops it on unmarshal, recomputes a different payload, and reports the
signature as not verifying. ADR 0007 handles that for its fields by writing
them only under a compliance profile. That will not work for timings, because
they are wanted on every run.

## Decision

1. **The note carries `timings`, outside `SigningPayload`.** It is excluded from
   the record's payload in the same way `carried_original` is. An older
   verifier drops the field and verifies the same bytes it always did. A note
   without timings is unchanged byte for byte. The golden-note e2e tests pin
   this: they strip `timings` and compare everything else against goldens
   captured before the field existed.
2. **The timings carry their own signature**, made by the record's key over
   `"warden-timings-v1\n" + JSON{run_id, commit_sha, evidence_chain_root,
   public_key, algorithm, timings}`. The context prefix keeps the two
   signatures in separate domains: a record payload is a JSON object, so it can
   never start with that prefix, and neither signature can be replayed as the
   other. The binding fields stop a timings block being moved onto another
   run's note. An unsigned record gets unsigned timings, because the timings
   must not claim a signer that the record lacks.
3. **A push asks the signer for at most one signature that can prompt.** Only
   warden's own key signs the timings. That key is an in-process ed25519 file
   key, so a second signature never prompts. An SSH signer shells out to
   `ssh-keygen -Y sign`, and with an `sk-*` hardware key or a confirming agent
   every signature needs a touch or a yes. Asking twice would double the
   prompts on every push, and a missed second prompt would stall the push until
   it timed out. So an SSH signer signs the record only, the timings are
   written unsigned, and the run prints a line saying so. They are never left
   unsigned silently. A timings signature that fails under warden's own key is
   reported the same way. Two alternatives were rejected:
   - *Folding a digest of the timings into the record's one signature* changes
     `SigningPayload`, which is exactly what decision 1 rules out.
   - *Signing one combined blob instead of the record's payload* would leave
     older verifiers nothing they can check.
4. **A re-attestation carries no timings of its own.** It runs nothing. The
   source run's timings are signed over the source commit and key, so rebound
   to the target they would read as edited. They stay, signed and intact,
   inside `carried_original`.
5. **Timings never decide anything.** `Attests`, `VerifySignature`, trust,
   scope and exit codes do not read them. An edited duration fails only
   `TimingsSigned`, which `verify --json` reports as `timings_signed`. A clock
   that steps backwards clamps durations to zero. The verdict stays the same.
6. **The run output carries the figures for every run, passing or failing,
   and for one that ends in an infrastructure error.** A failing run writes no
   note. `warden run … --timings-json PATH` writes a `warden.timings/v1`
   document whatever the outcome. A run that ends in an error (a kernel
   failure, a lost engine) has its outcome reported as `error`. The step that
   was in flight is marked `error` and timed up to the error. A sibling that
   had already finished keeps its own verdict. The plain (non-TUI) run
   prints a timings table after the verdict.
7. **Only observed facts are recorded.** A step is timed from its launch to its
   result coming back, and any wait inside the step counts towards its time. A
   batch is timed from before its setup to after its last step, so a parallel
   batch shows what it cost the run. A planned step that the run never reached
   is `not_run` and has no times. It is not given a zero, which would read as
   "ran instantly". An agent step whose isolation clone failed is timed from
   the clone attempt.

## Consequences

- Older verifiers keep verifying every note. No note version bump is needed.
- Timings in a note are only as trustworthy as the record's key, and only
  `timings_signed` says that they are intact. A consumer that needs this checks
  that flag.
- A repository that signs with an SSH key gets unsigned timings in its notes,
  and its runs say so. That is the price of never prompting twice.
- `--timings-json` is a new flag. An older warden rejects it with exit 2, so a
  runner has to pass it only to a warden that has it.
- The interactive TUI keeps its live per-step timers. A run given
  `--timings-json` skips the TUI, because it is a machine run.
