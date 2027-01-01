# ADR 0025 — A check says when it runs and where its result counts

- Status: **Accepted (owner, 2027-01-01)**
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

- **Nothing reads the recorded results yet** (see the second slice below). The
  first slice could not run the moved checks at all.
- A command that emulates or cross-tests another platform inside itself runs on
  the machine's platform as far as warden can see. Do not declare a platform for
  it.
- Dropping a step from `schedule` or `release`, or changing the platform of a
  step listed only there, is not compared by `verify`.
- A warden older than this one ignores `steps.schedule` and `steps.release`
  without a word (it still claims nothing about them). It refuses `platforms`.
- An older verifier drops `step_platforms` and then reports a signature that
  does not verify. Only repositories that declare a platform write it.

## Decided by the owner on 2027-01-01

1. **A listed step on another platform stops the push**, as the first slice
   does. Passing would let one line of configuration take a check off the push
   without a policy change anybody sees.
2. **Results of scheduled and release runs go to a notes ref of their own, per
   platform**, so the push's note is never replaced. Built in the second slice.
3. **`platforms` also chooses the container platform of its step**, so warden
   runs an emulated check itself and records what ran. Not built yet.

## Second slice: running a lane and keeping its result

`warden run schedule` and `warden run release` are what a scheduler or a
release job calls. Warden starts neither by itself.

- The steps of the lane run on `HEAD` in a disposable worktree, without the
  rules of `rules:`, without a cache and without `pre_push_prefix`. A scheduler
  that has a queue puts the command in it.
- A step that counts on another platform is named and left to that machine.
  Where no step is left, the command exits 78: nothing was checked.
- A run writes one signed record, of the machine it ran on, to
  `refs/notes/warden-lane/<os>-<arch>` of that machine, and publishes it. It
  never writes another platform's. Each step in the record carries the
  platform it ran on. No signing key, no run.
- **A later result of a step on a platform wins over an earlier one, also when
  it did not pass**, so a red night is not hidden behind the green one before. The record
  says `passed`, `failed`, or `blocked` for a run the machine or a question for
  a person stopped. A step that changed the checked files makes the run
  `failed`. A run that reaches no verdict (interrupted, or an error of warden's
  own) writes nothing.
- The worktree is made by the rule of a push, and drifted packages are recorded
  as a push records them.
- A commit's note there holds, by lane, every run of that platform's machines
  that still holds the newest result of a step on a platform, so a run that
  left a step out does not take the step's earlier result away. In the same
  second, the run that did not pass counts.
- The record names its lane and leaves `commit_sha` empty. No warden, old or
  new, accepts it as a push's note.
- The push's note, its ref and the branch are not touched.

## Third slice

- **`platforms` chooses the container platform of its step.** With container
  execution the engine is asked for a container of the declared `linux/amd64`
  or `linux/arm64`, whatever `execution.platform` says, and the environment
  that ran is recorded. Where the engine cannot give it, the step is not run:
  a push stops, as for any step of another platform; a lane run names it as
  `not run here` with the reason, records nothing about it and runs the rest.
- A container step that a lane run never reached, with no `execution.platform`,
  is filed under `linux` on the machine's architecture, so that the run's
  failure counts there.

**Should a release run go without the build cache? Yes, and it does.** The
cache that warden keeps per clone (compiler output, not step results) is what
makes a push fast, and what an earlier run left in it is used again. A release
result is what ships on, and a release run is rare enough to build from
nothing. A scheduled run uses the cache as a push does. Caches that a tool
keeps outside warden are that tool's own. Neither lane takes an earlier result
of a step from the step cache or a prediction.

## Release condition

`warden verify --release --commit <sha> --key <fingerprint>` is what a release
job asks. It is met when every step of `steps.release`, as committed at that
commit, passed on exactly that commit in a run signed by a pinned key.

- The records of every machine are read together, and each step on each
  platform stands as its newest run there says.
- A step with a declared platform needs its pass there. Any other step needs a
  pass on at least one platform, and is unmet while the newest result on any
  platform is not one.
- The run as a whole must have passed: a run in which another step failed does
  not count for the steps that succeeded in it.
- The keys come from the caller alone. The commit under test names its release
  steps, not who may vouch for them.
- The results are read from the clone and the remote together. A remote that
  cannot be asked is not met: it may hold a later failure.
- A lane run reads the configuration committed at the commit, not the file in
  the checkout.

**How old may a result be?** A result is about one commit and stays true of the
code, but not of what the run took from outside it (a registry, a scanner's
rules, a service). A run that is interrupted records nothing, so an earlier
pass stays. By default no age limit applies, because the right one depends on
what the steps reach outside the commit; `--max-age` sets one, and a release
job that wants certainty runs the lane just before it asks. Whether there
should be a default limit is open for the owner.

## The lists against the target

`verify --against` also covers the release and schedule lists. The lists are
read from the target's tip and from the commit's own configuration (ADR 0020).

- A step the target lists under `steps.release` or `steps.schedule` that the
  commit no longer lists there is named, whether it was removed or moved. With
  `--require-reference-steps` it fails, as a dropped push step does. `--range`
  does the same against its BASE.
- A step that stays in its list and gets, loses or changes its `platforms:`
  entry is named with both platforms, and fails the same way.
- `verify --release --against REF` also requires every step of the target's
  `steps.release` to have passed, on the platform the target counts it on. A
  target that cannot be read is not met.
- Without `--against`, the list of release steps comes from the commit itself.
  A release job should give `--against`.
