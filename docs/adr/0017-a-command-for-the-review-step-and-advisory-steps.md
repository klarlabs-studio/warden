# ADR 0017 — A command for the review step, and advisory steps

- Status: **Accepted (owner, 2026-12-23)**. The owner's reason: "warden
  should be independent of vee and as with npm I can configure: review:
  "vee ."" (`vee .` is only an example of a command.)
- Date: 2026-12-23
- Issue: #524 (stage 2). Stage 1, vee on pull requests as a check that is
  not required, is #525.

## Context

A repository wants a second read of each push by an AI reviewer, shown to
the developer, without letting the reviewer stop the push. Today that is not
possible:

- `review` is an agent step. It runs a coding agent with a fixed
  instruction; `commands.review` is silently ignored.
- Every step decides the gate. A check a team wants to see, but not to be
  blocked by, has to be left out.

An earlier draft of this ADR bundled vee as a preset: warden would run vee,
parse its JSON, and record vee's version, review id and digest in the note.
**The owner rejected it: warden stays independent of the tools it runs.**
vee is one command among many, like `nox scan .` in `security-scan`.

## Decision

Two generic changes; nothing in warden names a tool. warden runs whatever
command the configuration names, and no tool has to offer a special form for
it.

```yaml
commands:
  review: "./scripts/review.sh"   # any command
steps:
  pre_push: [credentials, lint, test, review]
advisory: [review]                # shown, never stops the push
```

1. **`commands.<step>` also applies to the agent steps** (`review`,
   `intent`, `document`). With a command, the step is an ordinary command
   step: exit 0 passes, anything else fails. Without one, the agent runs as
   today. Under a profile that governs agent steps (`standard`, `strict`),
   a command for an agent step is refused at load: the profile isolates the
   agent and requires it to run, which a command is not. A repository there
   gives the command another step name.
2. **`advisory: [step, …]`** names command steps whose result is shown and
   never stops the push. A non-zero exit, a timeout or a missing program is
   printed with its output, and the gate goes on.

## What an advisory step may claim

- **Never shown as passed.** Locally the line reads "review: exit 1,
  advisory", "review: exit 0, advisory" or "review: timed out, advisory"; a
  step that could not start reads "review: did not run (…), advisory", and
  the command's output follows. The timings, the `warden/gate` status, the
  pull request comment and `feedback status` say "advisory", never
  "passed".
- **The note records only that it was advisory.** The step's evidence entry
  is `review.advisory`; under a profile its `StepOutcomes` entry is
  `advisory`. No output, no findings and no counts enter the note: notes are
  public in a public repository, and a finding published before it is fixed
  points at the weakness.
- **It never satisfies a required step.** An advisory step records no
  execution contract, so `verify --require` refuses it, and conformance
  accepts only listed outcomes, so `--min-profile` refuses it too.
- **Refused at load** for `credentials` (a secret in a commit cannot be
  taken back) and for any step the configured profile requires.
- **Blocking is leaving the step out of `advisory`.** Nothing else changes:
  the same command then decides the gate like `lint`.

## Credentials

The command runs with the developer's environment, as every command step
does; warden adds no key of its own. A run on foreign code (a fork's pull
request in CI, a Kiln run on a change from outside) gets no credentials, so
a reviewer that needs a login fails there, and as an advisory step that
shows as "exit N, advisory" without stopping anything.

## Not now

- A `{base}` placeholder or a push-base variable for every command. The tool
  can find its own base (a `--base main` flag, or its own detection), and
  warden today reads the push's base only after the steps have run.
- Parsing a tool's output, reusing a tool's earlier result, or recording a
  tool's version: each would tie warden to one tool.

## Consequences

- Any reviewer, scanner or slow check can run on every push as an advisory
  step, with no change to warden when the tool changes.
- `advisory:` is a new configuration key. An older warden refuses a
  configuration that uses it, so a repository adds it after its machines
  run the release that knows it.

## Decision record

- 2026-12-23: Proposed as "vee as an advisory reviewer" (preset, parsed
  output, separately signed review record).
- 2026-12-23: Accepted by the owner with the preset, then corrected the same
  day: warden stays independent of vee. Rewritten as a generic command for
  the review step and generic advisory steps. Accepted (owner, 2026-12-23).
