# ADR 0020 — verify names the steps a note skipped that the target branch requires

- Status: **Accepted (owner, 2026-12-25)**
- Date: 2026-12-24
- Issue: #545 (second acceptance point: a dropped required step must not read as a fresh pass)

## Context

A note records the steps its gate ran (`steps_run`). The gate runs the steps that the **commit's own** `.warden.yaml` lists. So a change that removes `unit` from that file gates itself without `unit`. The note is honest about what ran, and `verify` passes it: nothing compares `steps_run` with anything.

`why` shows the steps, but only to someone who reads it. `--min-profile` does not help, for two reasons:
- it checks a profile's built-in required steps (`lint`, `test`, and `security-scan` under strict), never a repository's own steps such as `unit`;
- a repository without a profile has nothing to check against.

Only protected `--requirements` (container execution contracts) refuse a weaker policy today. They cover container steps only.

To say "this note skipped a step that is required", verify needs a **reference policy**: a policy the commit under verification cannot edit.

## Decision

### 1. The reference is the target branch's policy, named by the caller

`verify --against REF` names the branch the commit is to be judged against, for example `--against origin/main`. The reference policy is the pre-push step list that the config **at the tip of REF** resolves to, through its `extends:` chain.

`verify --range BASE..HEAD` uses BASE as the reference with no flag needed. It already reads BASE's `profile:`, roster and forge policy from BASE, the trusted side, for the same reason.

Without `--against` or `--range` there is no reference. verify then prints `no base policy to compare` and never reads the silence as a pass.

### 2. Why the target tip, and neither the push base nor the merge base alone

| Candidate | Where it fails |
|---|---|
| **the push base** (`covers_from`) | A branch drops `unit` in its first push. That push is named. Its second push has the first as its base, whose policy already lacks `unit`, so the line disappears and verify is silent again. |
| **the merge base** of the commit and the target | The branch author chooses it. A branch forked from a target commit **older than the one that added `unit`** has a merge base whose policy never had `unit`, so nothing is named. Yet the branch merges into a target that requires `unit`, and its commits were gated without it. Forking from an old commit is enough; nobody has to edit the config. |
| **the target tip** (chosen) | The branch cannot move it. It is the policy the merged result will be gated under. |

The cost of the tip: a step the target **added after the branch forked** is named on the branch's notes too. That is true, not noise: those commits were not gated under the policy they merge into. Updating the branch (merge or rebase onto the target) clears it, as a forge's "branch must be up to date" rule does.

verify prints the reference it used, as ref and commit, for example `reference: origin/main at 6fdb2716`. A reader can then see a stale local ref for what it is.

### 3. What is compared

- The reference's pre-push steps, **minus** those the reference's own `rules:` skip for this change. A rule's paths are matched against `diff(merge-base(REF, commit), commit)`. The rules come from the reference, never from the commit.
- These are compared with the note's `steps_run` and, where the note records them, its step outcomes.
- A step that is in the reference, but neither in `steps_run` nor skipped by a reference rule, is **missing**.
- A step the note lists but whose recorded outcome is `skipped`, or that has no recorded outcome, did not run. It is **missing**, shown as "listed but skipped", when the reference has something to execute for it:
  - a command (for a built-in shell step, a custom step or an agent step's own command);
  - an agent with a command (for an agent step);
  - for a custom step without a command, its binary;
  - `credentials` always.

  `rebase` and per-workspace steps are never missing for a skip: whether they do work depends on the repository and the change at run time, not on policy. A step the reference would skip too (no command, no agent) is not missing either.
- `cached` and `predicted` outcomes count as run.
- A step that was **advisory** in the note is **missing**, unless the reference has it as advisory too or has nothing to run for it (amended 2026-12-26, see below). The note's evidence says `unit.advisory` with or without outcomes.
- A note that records no outcomes is compared by name only, and verify says so: "outcomes not recorded: compared by step name only".
- A re-checked note (`reattest --runner`, ADR 0013) lists only the steps it re-ran. The steps it **carries** count too, since 0.56.0: only when the whole note holds, with both signatures by the trusted keys, the same tree and the same policy, and each by the outcome it has in the original note. A carried step that was skipped or advisory there is missing. Before 0.56.0 every carried step was named as missing, which was too strict.
- A step the note ran that the reference does not have is listed for information only (`extra`); where outcomes are recorded, a step the note listed but skipped is not one it ran and is not extra. In `--range` extra steps appear in `--json` only, and each compared commit says in text and JSON whether its outcomes were recorded.
- A comparison that cannot be made changes no exit code without the flag. The cases: the reference does not resolve, its config does not load, or there is no merge base (a shallow clone, unrelated history). verify prints "no comparison: <reason>"; with `--require-reference-steps` it fails.

### 4. What verify says

| Output | Content |
|---|---|
| a named line | `steps the target policy runs that this note did not: unit (reference: origin/main at 6fdb2716)` |
| `--json` | `"reference": {"ref": "origin/main", "sha": "…"}`, `"steps_missing_from_reference": ["unit"]`, `"steps_not_in_reference": [...]` |
| exit code | **unchanged**. The line is a report. |

Failing is opt-in: `--require-reference-steps` turns any missing step, and a comparison that could not be made, into a failure, with exit 1 and reason `reference-steps`. On the target tip itself nothing is compared, with or without the flag, so a run on the target after the merge does not fail. A comparison that could not be made fails with a reason of its own, `reference-unavailable`. On one commit the flag is a gate, like `--min-profile`: it needs a pinned `--key` and never takes the roster from the checkout under test. The plain `--against` report keeps the roster fallback, because it decides nothing. A note that records no step outcomes is compared by name alone, so a step it lists but skipped passes under the flag; whether the flag should refuse such notes is open until outcomes are recorded in every note. Under `--range`, the same flag applies to every commit. No profile turns it on. A profile's required steps are a fixed built-in set and cannot express "whatever this repository's target requires".

### 5. Who controls the reference

- **The branch:** the reference config is read at a commit on the target branch. The commit under verification cannot change it, and choosing a fork point does not change the target tip.
- **Whoever can push to the target:** they control the reference, and branch protection governs that, as it governs everything else on the target.
- **The caller:** names REF, so a caller with a stale or wrong REF gets an old reference. That is why verify prints the reference's commit. A CI job should name a ref it has just fetched.
- **A note never chooses its own reference.** `covers_from` and anything else in the note are not used.

## Cases

| Case | What verify says with `--against origin/main` |
|---|---|
| **Two pushes.** A branch drops `unit` in push 1 and adds a commit in push 2. | Push 1's note: `unit` missing. Push 2's note: `unit` still missing. The reference is the target tip, not push 1. |
| **A rebase.** The branch is rebased onto a newer target. | The rebased commits need new gates (a note binds one commit). Their notes are compared with the target tip at verify time. If the target dropped or added a step meanwhile, the comparison follows the target. |
| **A step renamed on purpose.** `unit` becomes `unit-tests` on the branch. | `unit` missing, `unit-tests` extra. With `--require-reference-steps` this fails until the rename is on the target. The intended path is to land the rename on the target in its own reviewed change. There is no alias mechanism: an alias in the branch's config would be a branch-controlled way out, and one in the target's config is not needed once the rename lands there. |
| **A step dropped on the target itself.** A commit on `main` removes `unit`. | The target tip lacks `unit`, so later notes are not asked for it. This is a policy change by whoever controls the target, reviewed there; it is not a gate claiming more than it ran. verifying the dropping commit against the target compares it with its own policy, and verify says so (`the reference is this commit's own policy`) so it is not read as checked. |
| **No target named.** | `no base policy to compare`. No fields in `--json`. |
| **A first push, or a forge-made commit.** | Unaffected: the reference is the target, not a push base. A forge commit with no note is refused or forge-accepted as today. |
| **An external-run attestation** (`attest-external`). | Compared the same way when it lists its steps; otherwise `not compared (the attestation lists no steps)`. |

## Consequences

- **Good:** a dropped required step is named wherever the caller names the target, and in every `--range` gate, without failing any existing note.
- **Cost:**
  - a second config resolution per verify (at the reference);
  - a diff to the merge base, to apply the reference's rules;
  - a line that also names steps the target added after the branch forked.
- **Not changed:**
  - verify's exit code without the flag;
  - single-commit verify without `--against`;
  - what the note records.
- **Limits:**
  - A caller that verifies only by exit code, without the flag, sees no change.
  - The reference's rules are matched by the change's **paths** (and its risk), not by a branch name: a note does not record the branch it was pushed from. A reference rule that matches only a branch does not apply, and a step it would skip can be named.
  - The comparison is by step **name** and recorded **outcome**. A step kept by name but changed in what it runs (`unit: "true"`) is not caught here; that is the commands digest's job, a separate question.

## Amendment: an advisory step meets no requirement

- **Decided by the owner on 2026-12-26, in 0.56.** Until then this was a known limit: a branch could list a required step under `advisory:`, let it fail, and pass `--require-reference-steps`.
- **The target decides.** A step that is advisory on the target itself is not required, and passes as before.
- **It fails at once,** without a release that only warns, and only under the flag. The report line without the flag names the step too.
- **The message says what to do:** make it a normal step again, or change the rule on the target first.

**Where an advisory step still counts as passed, and why:**

| Where | Why |
|---|---|
| `verify` without `--against`, and `doctor` | there is no reference: the commit's own policy says the step may fail |
| `verify --range` without the flag | it names the step and decides nothing, as for a dropped step |
| the `warden-gate` action and the GitLab template, unless `require-reference-steps` is set | off by default, so that nobody's CI changes without choosing it. A dropped step passes there too |
| `attest --sign`, and the summary with `--predicate vsa` | both say what plain `verify` says. The full statement shows `unit.advisory` in its evidence; the summary has no place for steps |

`--min-profile` is not in the table: a step that a profile requires cannot be advisory (ADR 0017).

## Golden-fleet scenarios (added with the code)

- **Two pushes:** the target has `unit`; the branch drops it in push 1 and adds a commit in push 2. Both notes name `unit` with `--against`; the second is the case a push-base reference would miss. Without `--against`: `no base policy to compare`.
- **Stale fork:** the branch is forked before the target added `unit`. `unit` is named.
- **Renamed:** `unit` missing and `unit-tests` extra; fails only with `--require-reference-steps`.
- **Dropped on the target:** later notes are not asked for `unit`; the dropping commit reads `the reference is this commit's own policy`.
- **A rule on the reference** that skips `unit` for `docs/**`: a docs-only change is not named.
