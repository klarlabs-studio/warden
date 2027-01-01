# ADR 0025 — A check says when it runs and where its result counts

- Status: **Proposed**
- Date: 2027-01-01
- Issue: #545

## Problem

Checks that take seconds and checks that take half an hour share one push. On a
machine that can run one heavy test at a time, the second kind holds up the
first. A repository needs to move a check to another time without that check
ever reading as passed.

## What exists, per requirement of the issue

| Requirement | Already works | Missing |
|---|---|---|
| a repository names its platforms; one platform writes nothing | `execution.platform` for container checks, one for the repository | nothing says which platform a host check's result is for |
| each check: at a commit, at a push | `steps.pre_commit`, `steps.pre_push`, rules by path, branch and risk | — |
| … on a schedule, before a release | a scheduler can run `warden run pre-push --attest-only` | that runs the push list again, and its note replaces the push's |
| a result counts only for its platform | container checks record theirs; `verify --requirements` checks it | host checks record none |
| a moved check reads "not run here" | — | the push says nothing; `steps.schedule` is read and ignored |
| before a release: green on the exact commit | `verify` per commit | one note per commit, so no second lane or platform can be added |
| moving a check follows the rules of dropping it | `verify --against TARGET --require-reference-steps` (ADR 0020) | the platform is not compared |

The last row needs no new setting. With `test-amd64` moved out of
`steps.pre_push` on a branch, warden 0.60.1 already says:

```
$ warden verify --against origin/main --require-reference-steps --key <fingerprint>
unverified bac6eee93228 — reference-steps: steps the target policy runs that this note did not: test-amd64; run the checks
```

## Decision (first slice)

```yaml
commands:
  test: "…"
  test-freebsd: "…"
steps:
  pre_push: [test]
  schedule: [test-freebsd]   # new
  release: [test-freebsd]    # new
platforms:                   # new, optional
  test-freebsd: freebsd/amd64
```

1. **Two more keys of `steps:`.** A push prints, on a line of its own,
   `not run here: test-freebsd (on a schedule and before a release, counts on
   freebsd/amd64)`. The commit status, the agent surfaces and `policy explain`
   say the same. The step is not in the note, so nothing reads it as run.
2. **`platforms:`** holds a command step to one `os/arch`. The platform is the
   one warden runs the command on: the machine, or the container. The note
   records it, signed (`step_platforms`).
3. **A listed step on another platform stops the gate** (exit 78). It is not
   run and not skipped. So declaring a platform never takes a check off the
   push; only moving it in `steps:` does, which ADR 0020 already judges.
4. **`verify --against` compares platforms.** A step the target counts on one
   platform is missing from a note that has no run on it.
5. Warden starts no scheduled or release run and knows no scheduler.

A repository that writes neither key sees no change in output, note or
configuration digest.

## Limits of this slice

- **Warden cannot run the moved checks yet**, nor record their results. The
  repository's scheduler or release job runs the command itself.
- A command that emulates or cross-tests another platform inside itself runs on
  the machine's platform as far as warden can see. Do not declare a platform for
  it.
- Dropping a step from `schedule` or `release`, or changing the platform of a
  step listed only there, is not compared by `verify`.
- A warden older than this one ignores `steps.schedule` and `steps.release`
  without a word (it still claims nothing about them). It refuses `platforms`.
- An older verifier drops `step_platforms` and then reports a signature that
  does not verify. Only repositories that declare a platform write it.

## Open, for the owner

| Question | Recommendation |
|---|---|
| A listed step on another platform: stop, or pass and say "not run here"? | Stop (built). Passing would let one line of configuration take a check off the push without a policy change anybody sees. |
| Where do results of the other lanes go? One note per commit holds one run. | A notes ref of their own, one entry per platform, so the push's note is never replaced. Then `warden run schedule`, `warden run release` and a release condition for `verify` that wants every `release` step green on the exact commit. |
| One container platform per repository cannot serve two platforms. | Let `platforms` choose the container platform per step, so warden runs an emulated check itself and records what ran. |
