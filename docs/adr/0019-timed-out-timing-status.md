# ADR 0019 — A step stopped by its budget reads `timed_out` in the timings

- Status: **Accepted (owner, 2026-12-24)**, accepted by the owner as
  proposed. Released only after kiln v0.15.0 is on the boxes (see
  "Release order").
- Date: 2026-12-24
- Issue: #545

## Context

A step that exceeds its `timeouts:` budget is killed. The run then prints a finding: "slow timed out after 2s", rule `step/timeout`, with a fix pointing at the budget. The gate fails and writes no note.

The timings say something else. The printed table, the `--timings-json` document and the timings in a note all record the step as `fail`, the same word an assertion failure gets. A reader of the timings alone cannot tell "the machine was too slow for the budget" from "the change broke a test". #545 asks for exactly that distinction: repeated slowdown must be distinguishable from an assertion failure.

This was seen on a real machine on 2026-12-24: a gate on a loaded machine ran into a test tool's own ten-minute limit while every test passed (decision 4). The probe for #545 reproduces warden's own case: `timeouts: {slow: 2s}` with `sleep 5` prints the finding, and the timings line reads `slow 2s fail`.

## Decision

1. **A step that warden stopped because its budget ran out gets the timing status `timed_out`** in all three places:
   - the printed table;
   - `warden.timings/v1`;
   - the note's timings.

   Its `duration_ms` is the time until warden stopped it.
2. **Nothing else changes.** The step still fails and the gate still fails, with the same exit code and finding. No note is written for a failed run, exactly as today. Timings stay metadata and never change whether a commit verifies (ADR 0009). An advisory step that times out stays `advisory`; its line already says "timed out, advisory" (ADR 0017).
3. **No new configuration key and no new field.** This is one new value of an existing string field.
4. **A tool's own time limit is not warden's to name.** A go test that panics after ten minutes exits non-zero, and warden did not observe a timeout, only an exit. It stays `fail`. The #545 example shows how to make warden's budget the one that fires: give the tool's own guard more room than the step's budget.

## Older readers (checked before this proposal)

| Reader | What it does with an unknown status | Effect |
|---|---|---|
| warden ≥ 0.49.0, verifying a note's timings signature | `TimingsSigningPayload` re-marshals the parsed `RunTimings`; `Status` is a plain string and round-trips unchanged | the signature still verifies; `verify --json` prints the value as it is |
| warden < 0.49.0 | knows no `timings` field and drops the block (ADR 0009 kept it outside the record's payload) | unchanged |
| warden's own renderers (`why`, `verify`, the printed table) | print the string | `timed_out` appears as written |
| kiln releases before 0.15.0 (0.14.3 the latest, 0.14.2 on the boxes) | do not read warden's timings at all | unaffected |
| kiln built from main between kiln#192 and kiln#358 (22 to 23 Dec 2026, never released) | drops the **whole** timings document on a status it does not know ("a step's status or outcome is not one warden reports") | loses every step's figures for that run |
| kiln main since kiln#358 | drops only that step's status and outcome; its time and every other step are kept | loses only the word |
| kiln from 0.15.0 | records `timed_out` | complete |

The same path was taken in 0.51.0, when `advisory` was added as a timing status.

**But a failed run writes no note.** So `timed_out` only ever reaches:
- the printed table;
- `--timings-json`, which kiln reads after a failed gate;
- a note's timings, through an advisory step only (which stays `advisory`, decision 2).

The note format therefore does not change in practice. The table and the JSON document do.

## Release order

warden's `timed_out` is released only after kiln v0.15.0 is on the boxes. The change may merge any time before that. kiln releases before 0.15.0 do not read warden's timings at all; a kiln built from main between kiln#192 and kiln#358 drops the whole timings document on a status it does not know; from 0.15.0 kiln records `timed_out`.

## Consequences

- A runner that records timings (Kiln, `--timings-json`) can count timeouts per step over time and tell a machine that is too slow from a broken change. This uses the timing evidence that already exists (kiln#192), not a new scheduler.
- kiln learns `timed_out` in its v0.15.0, before warden releases it (see the release order above).
- The #545 example's scene 5 and its golden-fleet scene flip from `fail` to `timed_out`, and the README row loses its bold "gap".

## Not now

- A `slow` status, or a threshold that compares durations across runs. That would need history warden doesn't keep; a runner that keeps it can decide.
- Parsing a tool's output to recognise its timeout text.

## Decision record

- 2026-12-24: Proposed (#545).
- 2026-12-24: Accepted by the owner as proposed. Release order added: after
  kiln v0.15.0 is on the boxes.
