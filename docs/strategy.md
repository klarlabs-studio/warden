# Warden product direction

- Status: **Proposed**. Of the owner decisions at the end, those marked
  "Decided" are made; the others are still open.
- Date: 2026-12-06
- Baseline: `main` at `9f59224`; installed binary `warden v0.47.1`
- Scope: product direction and a current-state audit. It specifies no feature
  work.

## Positioning

> **Don't just run checks. Prove they passed.**

Hook managers such as pre-commit, prek, Lefthook and Husky run checks.
Signing and attestation tools such as gitsign, gittuf and Chainloop prove
identity or policy. Warden sits between the two. It runs the repository's
existing checks in an isolated snapshot of exactly what is being committed or
pushed. It then writes a signed, commit-bound record that anyone with a clone
can verify.

Warden is the source-assurance stage of the Klarlabs chain (Warden → Kiln →
RollOps). It must remain useful as an open-source tool on its own, with no
other Klarlabs component installed.

What Warden is **not**:

- **Not a hook manager.** It runs the hook manager the repository already
  uses. It does not re-implement environment provisioning.
- **Not a reviewer or a scanner.** It orchestrates checks that other tools
  perform, and records which ones ran (priority 5).
- **Not a CI replacement.** It can make some CI jobs safely skippable when a
  verifiable record exists. CI remains the authority for anything Warden did
  not observe.

The claim carries a precondition. *Prove they passed* is only worth making if
Warden never records a pass it did not observe. The audit below shows that this
is not yet true in every case. Closing those cases is part of priority 2.
Publicising the claim depends on it (decision D1).

## Priorities (owner's order)

1. Near-frictionless adoption for existing hook configurations: prek,
   pre-commit, Lefthook and Husky.
2. Measure commit and push latency, CI minutes saved, and genuine verification
   coverage across the owner's own repositories.
3. Make verification and audit reports understandable without installing the
   rest of Klarlabs.
4. Demonstrate a person and an agent working on the same benign project, with
   consistent quality policies and independently verifiable records.
5. Keep Warden independent of Vee and Nox: it orchestrates checks; it does not
   become a reviewer or a scanner.

## Method

The audit used three kinds of evidence:

- **Code and tests:** read on `main` at `9f59224`.
- **Runs:** the installed `warden v0.47.1`, run in disposable repositories
  under a session scratch directory. Each repository had local bare remotes.
  No hooks were changed in any real repository.
- **Configurations:** where possible, real configurations from the owner's
  repositories, copied rather than edited:
  - a `.pre-commit-config.yaml` from a Go repository;
  - a Husky v9 setup that runs `npx lint-staged`.

  None of the owner's repositories uses Lefthook, and none has a `prek.toml`.
  Those two configurations were written in the upstream documented formats and
  checked with each tool's own validator (`lefthook validate`,
  `prek validate-config`).
- **Tool versions:** pre-commit 4.7.0 and prek 0.6.0 were installed in a
  scratch virtualenv; Lefthook was 2.2.2.

Timings are single samples taken on a shared machine with a load average of
about 7. They show orders of magnitude only and are not benchmarks.

Classification:

- **proven** — exercised end to end in this audit and behaved correctly.
- **present-unverified** — the code and tests exist, but this audit did not run
  the feature end to end, or ran it and it did not behave correctly.
- **missing** — not implemented.

Some defects found here were already recorded by an earlier internal audit and
are still open. This note names them by effect only. Reproduction details stay
with the maintainers until fixes ship (decision D2).

## Audit matrix

### Priority 1: adoption from existing hook configurations

| Capability | Status | Evidence |
|---|---|---|
| `warden import` previews; `--write` saves `.warden.yaml` | proven | Ran on every trial repository. |
| pre-commit YAML → `pre-commit run --all-files` | proven | The owner's config produced one `lint` command for nine hooks, and the gate ran all of them in the disposable worktree. Fixers that modified files failed the step (`go fmt … files were modified by this hook`). |
| Gate surfaces a broken hook config | proven | The real config named a hook id that does not exist at its pinned `rev`. pre-commit was not installed on this machine, so the config had evidently never run here. The first gated commit failed and named the hook. This is the product thesis in one run. |
| Missing hook runner fails closed with a diagnosis | proven | Without `pre-commit` on `PATH`: `step/missing-toolchain … the command never ran`. Exit 78, and the commit was blocked. |
| pre-commit `repo: local` / `language: system` test hooks lifted to `test` | present-unverified | Unit tests only (`precommit_test.go`). The owner's local `golangci-lint` hook, which is not a test hook, correctly stayed inside `lint`. |
| **prek** | **missing** | `prek.toml` (prek's default format since `prek init`) imports nothing: "no commands detected". A prek user's `.pre-commit-config.yaml` is mapped to the `pre-commit` binary, so on a prek-only machine the gate fails with `pre-commit: command not found`. |
| Lefthook `commands:` map | present-unverified | Imported **only** when a command is literally named `lint`, `test` or `security`/`audit`/`sec`/`scan`. A command named `golangci` imported nothing. |
| Lefthook `jobs:` list (2.x) | missing | A `pre-push` `jobs:` list with `test` and `govulncheck` imported nothing. |
| Lefthook templates (`{staged_files}`, `{push_files}` …) | missing | Copied verbatim. The step then failed: `lstat {staged_files}: no such file or directory`. |
| Lefthook `extends`/`remotes`, `lefthook-local.yml`, `.lefthook.yml` | missing | Not read (`importer.go` reads `lefthook.yml` / `lefthook.yaml` only). |
| Husky `pre-commit` bridge | proven | With a Husky v9 + lint-staged setup, an already-formatted change passed in 0.9 s. An unformatted one failed with the bridge's "changed tracked files/index" message, and nothing was committed. |
| Husky + lint-staged auto-fix and re-stage | missing (by design) | The dominant Husky pattern is to format and re-stage at commit time. Under the bridge it always fails until the developer formats by hand, which changes developer workflow. |
| Husky `core.hooksPath` detection | proven | `init` refused with exit 1, naming both paths and pointing to the docs. |
| Husky non-pre-commit hooks | present-unverified | Reported as "not imported", which is correct. They stop running once `core.hooksPath` is switched to Warden. |
| `init` over an existing foreign hook (prek, pre-commit, Lefthook, Git LFS) | proven (safe), missing (path forward) | `init` refuses ("already exists and is not warden-managed; refusing to overwrite") and exits 1, without suggesting a remedy. There is no chain or adopt mode. **Git LFS:** `git lfs install` writes `pre-push`, so an LFS repository cannot adopt Warden's pre-push gate without hand-chaining. Removing the LFS hook would stop LFS uploads. |
| Imported config minimality | missing | `import --write` writes every field of the config struct: 60 lines for one command. The loader rejects unknown keys (`KnownFields(true)`), so a config written by a newer Warden includes keys an older Warden refuses. Inferred from code, not run. |
| Imported hook selection honoured | present-unverified | Import writes `hooks.pre_push: false`, yet `init` armed both hooks. |
| Partially staged files | proven | The gate validates exactly the staged snapshot. With good content staged and bad content unstaged, it passed. With bad content staged and good content unstaged, it failed. |
| Gating `git commit -a` | present-unverified (**open defect**) | Gated against the wrong tree in one shape. Known from the earlier audit; reproduced again here on v0.47.1. |
| Overhead vs native runner | present-unverified | The same nine hooks took 3.0 s warm through Warden and 3.2 s with `pre-commit run --all-files`. Equal within noise, n = 1. Running native pre-commit on staged files only would be faster than `--all-files`. Not compared. |

### Priority 2: measurement

| Capability | Status | Evidence |
|---|---|---|
| Bypass rate across repositories (`warden fleet status`) | present-unverified | Ran on the trial repositories. It misclassified a repository whose branch had been pushed to a non-`origin` remote: "no remote; the pre-push gate has never run". `doctor` said "UNPUSHED (never pushed)" for the same commit, and `audit` called it "unverified". That is three classifications of one fact. |
| Per-run latency recorded | missing | A RunRecord stores a timestamp, not durations. `.git/warden/` holds no run history. The CLI prints no timings. |
| Per-step outcomes recorded | present-unverified (**open defect**) | `StepOutcomes` is written only under a compliance profile. Without one, a step reported as "skipped, no command configured" (and a rebase "skipped, no integration base") is recorded as `test.pass` / `rebase.pass`. `verify` then printed `validated … 3 steps` when one had run. This is the project's recurring defect, and it blocks any honest "genuine coverage" number. |
| CI minutes saved | present-unverified | `warden ci plan` and the shadow-plan / completed-run measurement exist (`docs/ci-job-contracts.md`). They explicitly do not claim billed minutes saved. Measured on Warden's own CI only. |
| Agent gate retries | missing | Field report: agents in other repositories hit Warden push gates repeatedly. Not reproduced here. Nothing records retries, so the size and the cause are unknown. Candidate causes from the docs: an expected `failed to push some refs` after exit 3, approval refusals since 0.43, and lock contention (exit 75). |

### Priority 3: understandable without the rest of Klarlabs

| Capability | Status | Evidence |
|---|---|---|
| `verify`, `why`, `audit --format md`, `doctor`, `evidence` (md/json/OSCAL), `attest` (in-toto/VSA) | proven (they run standalone) | All ran without Kiln, RollOps, Vee or Nox. `why` explicitly states "outcomes: not recorded in the note", which is honest. |
| Reports agree with each other | present-unverified (**contradictions**) | See priority 2: `doctor`, `audit` and `fleet` gave three different classifications. `verify --commit` on a commit gated by the pre-commit hook says "pushed with --no-verify, or made outside warden" when neither is true. |
| Remote targeted by publication | present-unverified (**open defect**, the field report) | `git push fork main` sent the commit to `fork`. The note and `refs/warden/attested/*` went to **`origin`**, which never received the commit. Readers of `fork` see an ungated commit. Code: `service.DefaultRemote = "origin"`; the hook's remote argument is not passed to the runner. |
| Verification without the `warden` binary | missing | No published note format or spec. No recipe that verifies a note with standard tools (`ssh-keygen -Y verify`, `cosign verify-blob`). |
| Single human-readable report for a reviewer | present-unverified | `audit --format md` is close: a table and a summary. It explains neither the statuses nor how to re-verify. |

### Priority 4: a person and an agent, same policy, verifiable records

| Capability | Status | Evidence |
|---|---|---|
| Agent surfaces cannot approve a gate | present-unverified | 0.43.0 (#295/#336); golden-fleet scenario 7. Not run in this audit. |
| Compliance profiles (signed step outcomes, approval, authorship declarations) | present-unverified | ADR 0007 and `docs/agent-profiles.md`; frozen `@1`/`@2` digests. No trial repository used a profile. |
| Authorship signals (trailers, harness markers) | present-unverified | Recorded only under a profile. They are declarations, not proof of who wrote the change. The docs say so. |
| A public demonstration project | missing | — |

### Priority 5: independence from Vee and Nox

| Capability | Status | Evidence |
|---|---|---|
| No module dependency on Vee or Nox | proven | `go.mod` requires no Vee or Nox module. Vee is not referenced anywhere in the code. |
| Scanner-neutral security step | present-unverified (**coupling**) | `security-scan` delta mode parses Nox's report schema, baseline path and version pin. `init` adds a Nox scan when `nox` is on `PATH`. |
| Warden itself reviews or scans | present (**conflicts with priority 5**) | The default pre-push sequence includes the built-in agent steps `intent`, `review` and `document`, and a built-in `credentials` detector. Warden itself detects credentials and dispatches agent reviews unless the config overrides the defaults. |

### Summary

| Priority | proven | present-unverified | missing | Blocking defects |
|---|---|---|---|---|
| 1 Adoption | pre-commit delegation, Husky bridge, staged-snapshot correctness, safe refusals | Lefthook (name-only), overhead | prek, Lefthook jobs/templates, foreign-hook chaining (incl. Git LFS), minimal config | `commit -a` tree |
| 2 Measurement | — | fleet bypass rate, CI shadow plans | latency, retries, honest step outcomes | skipped step recorded as passed |
| 3 Reports | standalone CLI reports | cross-report consistency | binary-free verification, reviewer-ready report | publishes to `origin` regardless of remote; contradictory classifications |
| 4 Human + agent | — | approval refusal, profiles, authorship | demonstration project | — |
| 5 Independence | no module dependency | — | — | default review/credential steps; Nox-specific delta parsing |

## Competitor signals mapped to Warden

All 14 issues were confirmed **open** on 2026-12-06 via the GitHub API (title
and state only). None was reproduced. The middle column lists Warden
capabilities; the status column says how far each one has been checked.

| Issue | Request or problem | Warden capability | Status |
|---|---|---|---|
| pre-commit/pre-commit#1564 | Hook speed: skip the before/after diff via a read-only flag | Disposable worktree per step (ADR 0001). `writes:` marks tree-writers, so read-only steps batch in parallel. The Husky bridge compares tree hashes instead of diffing. | present; parity measured n = 1 |
| pre-commit/pre-commit#3162 | Install Rust tools with `--locked` | None: environments are delegated. The note records lockfile hashes (`sbom: go.mod sha256:…`). | gap; out of scope (hook manager's job) |
| j178/prek#2997 | Lock hook environments (`prek.lock`) | The note is bound to a commit, and the commit holds the hook configuration with each `rev`, and the lock file if it is tracked. That already names the *configured* versions; a digest in the note would add nothing. Which hooks ran is not recorded (#566, below) | configured versions: present; hooks that ran: not claimed |
| j178/prek#1238 | Remote / shared configuration | `extends:` (a local path) | partial; no remote, pinned base |
| evilmartians/lefthook#1647 | Pre-commit fixes on partially staged files | Validates exactly the staged snapshot; unstaged edits are never seen | proven (opposite trade-off: no auto-fix) |
| evilmartians/lefthook#832 | Apply a hook to all repositories | `extends:` plus `fleet status` across a directory of repositories | partial; per-repo `init` still required |
| typicode/husky#1520 | Re-initialisation clears hooks | `init` refuses to overwrite foreign hooks; `status` shows armed or inactive; `hooks repin` | proven |
| typicode/husky#1431 | Husky with Git LFS | — (`init` refuses LFS's `pre-push`) | missing; same root cause as foreign-hook chaining |
| gittuf/gittuf#1222 | Multi-repository policy fetching | `fleet status`; `trusted_keys` and policy are per repository | partial |
| gittuf/gittuf#951 | Time-limited approvals | `require_approval`; agent surfaces never approve | missing (no expiry) |
| sigstore/gitsign#98 | Credential caching | A machine-local signing key: no OIDC round trip, nothing to cache | proven (different trust model: machine identity) |
| sigstore/gitsign#611 | SLSA source attestations | `warden attest` (in-toto, `--predicate vsa`), ADR 0004 | present |
| chainloop-dev/chainloop#3265 | PR-mode attestations | `verify --range`, provenance CI gate, `attest-external` for forge-made merges | present; an open range-verification defect must be fixed first |
| chainloop-dev/chainloop#3825 | Attestation progress feedback | `warden attach`, live gate output, `feedback status` | present |

Signals for Warden's direction:

1. **Adoption fails at installation, not at checking.** Lefthook#832,
   Husky#1520 and Husky#1431 are all about hook installation and ownership.
   Warden's main friction point is the same: `init` refusing foreign hooks.
2. **Users want proof of which versions ran.** prek#2997 and pre-commit#3162
   ask for locked, reproducible environments. A note names the commit, and
   with it the hook configuration and a tracked lock file that were in force,
   without re-implementing provisioning. It does not say which hooks ran; see
   the correction under the first step for P1.
3. **Attestation tools struggle at the PR and repository edge.** Chainloop#3265
   and gittuf#1222 sit there. Warden's commit-bound span model already
   addresses part of it.

## Plan and exit criteria

The order follows the owner's priorities. One cross-cutting rule applies
throughout: **every new state or claim gets a golden-fleet scenario, built to a
known shape** (`e2e/goldenfleet_test.go`). Each exit criterion counts
artefacts, not exit codes.

### P1: adoption

| Step | Exit criterion |
|---|---|
| 1. **prek-aware pre-commit import** (first step, below) | `prek.toml` and `.pre-commit-config.yaml` both import. The first gated commit succeeds on a machine that has only prek, and on one that has only pre-commit. **Built in #558**: the tool runs its own configuration as a step of its own, not as `lint`. |
| 2. Minimal import output | `import --write` emits only non-default keys. A config imported on version N loads on version N-2. Golden test. |
| 3. Foreign-hook chaining in `init` | Opt-in `--keep-existing` (#559, [ADR 0021](adr/0021-run-next-to-an-existing-hook.md)): Warden runs the existing hook (Git LFS, a script, prek, pre-commit; Lefthook is refused, see step 4) **outside** the gate, with Git's own arguments and input. At pre-commit the existing hook runs first, because it may format and stage. At pre-push the gate runs first, because the existing hook may upload and nothing should leave before the gate has passed. A failure of either stops the commit or push. A Git LFS repository adopts the pre-push gate, LFS objects still upload, and an e2e test proves both. |
| 4. Lefthook 2.x import | **Built in #558**, differently from the first idea: nothing is translated. Lefthook runs its own `jobs:`, `commands:` and `scripts:` with `--all-files`, and a hook that cannot run faithfully is refused with a note. |
| 5. Truthful hook selection | Imported `hooks:` honoured by `init`. |
| **P1 exit** | Corpus: the owner's 15 pre-commit configs, 5 Husky directories, and published Lefthook and prek examples. ≥ 90 % reach a first gated commit in ≤ 2 commands (`import --write`, `init`) with the native hook set executed. 0 configs where a hook is dropped without an import note. p50 added latency ≤ 300 ms over the native runner on the same staged change. |

### P2: measurement (design only; not run fleet-wide)

**Prerequisites, as exit criteria in their own right:**

- A step that did not execute is never recorded as `pass`. Step outcomes are
  recorded in every note, not only under a profile.
- Publication targets the remote being pushed to.
- `doctor`, `audit`, `fleet` and `verify` agree on the golden fleet.

Until these hold, coverage numbers overstate.

**What to record: per gate run, local only**

One JSON line per run, appended to `.git/warden/metrics.jsonl` in the
repository's Git directory. It is never committed and never sent anywhere.

*Built in #562, in a smaller form: `history.jsonl` and `warden report`. It holds
no commit, remote, exit code, machine load or `invoker`; see
[ADR 0022](adr/0022-a-local-history-of-gate-runs.md). It is on by default
(D5).*

| Field | Purpose |
|---|---|
| `schema`, `warden_version`, `run_id`, `hook`, `started_at` | Identity |
| `head`, `tree`, `covers_from` | Ties the run to commits, and detects retries of the same tree |
| `wall_ms`, `lock_wait_ms`, `worktree_ms`, `publish_ms` | Where latency comes from |
| `steps[]`: `name`, `outcome` (`executed`/`cached`/`predicted`/`skipped_no_command`/`skipped_no_base`/`missing_toolchain`/`failed`), `wall_ms`, `exit` | Genuine coverage and per-step cost |
| `result` (`pass`/`fail`/`env`/`approval_needed`), `exit_code`, `push_performed`, `remote` | Funnel |
| `invoker` (`tty`/`agent-declared`/`ci`/`unknown`, from existing authorship signals) | Separates agent retries from human ones |
| `load1` (1-minute load average) | Lets samples taken on the shared machine be discarded or normalised |

**With versus without Warden**

| Question | Method |
|---|---|
| Commit and push latency | For each repository, replay the last N = 30 commits in a scratch clone. Alternate (a) the native runner on the staged snapshot with (b) `warden run pre-commit` on the same snapshot, in randomised order after one warm-up. Run sequentially, one heavy command at a time, and only when `load1` is below a threshold. Report p50 and p95 of (b) − (a). |
| Gate escapes | PRs whose CI failed after a green local gate, from `gh` on the owner's repositories. Compare before and after each repository's adoption point. |
| CI minutes | **Eligible** minutes: `ci plan` shadow decisions × the median duration of the same job when it ran. **Saved** minutes: only jobs that were actually skipped × that median. The two are never reported as one number. |
| Agent friction | Runs per distinct `tree` before the first `pass`, grouped by `invoker`. The field report becomes a number. |

**Genuine coverage**

A commit on the default branch since adoption counts as **genuinely verified**
only if all of the following hold:

- a note attests that exact SHA, or the commit is inside a recorded push span;
- `verify` passes with the repository's signer roster;
- every *required* step has outcome `executed` (or `cached`/`predicted` where
  the profile allows it) and a non-empty command.

Coverage = genuinely verified ÷ all commits since adoption. The remainder is
reported, never hidden, in separate buckets: planned-but-not-executed, external
attestation, forge-created, unpushed, bypass.

**Corpus**

About 68 local repositories under the owner's development directory contain a
`.warden.yaml`. A read-only harness iterates them: `warden fleet status --json`
plus the new log. It touches no hooks and runs one repository at a time.

**P2 exit**

- 14 days of logs from ≥ 10 active repositories.
- One report with p50/p95 commit and push latency (with and without), eligible
  versus saved CI minutes, genuine coverage %, and agent retries per tree.
- Every number traceable to log lines.

### P3: understandable without Klarlabs

| Step | Exit criterion |
|---|---|
| Publish the note format (`docs/note-format.md`) with a binary-free verification recipe | A reader verifies a note from a fresh clone using only `git` and `ssh-keygen` (or `openssl`). A CI job runs that recipe against a golden note. |
| One reviewer report: `warden audit --format html`, or md with an explanation of each status and the re-verify command | Every status in the report links to its definition. No two commands classify the same commit differently on the golden fleet. |
| **P3 exit** | Someone outside the project, given only the repository URL and the report, can state which commits are genuinely verified and reproduce that by hand. |

### P4: a person and an agent on a benign project

| Step | Exit criterion |
|---|---|
| A small public demonstration repository, for example a CLI unit converter, with `profile: standard@1` and checks imported from a pre-commit config | One person and one coding agent each land ≥ 10 commits under the same `.warden.yaml`. |
| Records | `warden evidence` shows every commit as verified, with authorship declarations for the agent's commits. The agent was refused approval at least once, and a person approved. |
| **P4 exit** | A third party clones the repository and verifies the whole history (P3 recipe). Agent retries per tree (P2 metric) ≤ 2 at p95. |

### P5: independence

| Step | Exit criterion |
|---|---|
| CI dependency guard | `go list -deps ./...` contains no Vee or Nox module. Enforced in CI. |
| Scanner-neutral delta gate | `security-scan` delta mode consumes generic SARIF (already ingested by `diagnostics:`). Nox becomes one producer among several. Golden test with a non-Nox SARIF producer. |
| Defaults orchestrate only | Default policy decided under D4. If accepted, no built-in step performs review or detection logic of its own; `credentials` and `review` remain opt-in recipes. |

## Smallest first step for P1: prek-aware pre-commit import

**Why this one.** prek is a drop-in for the pre-commit format and the
fastest-moving entry point. Today it is the only one of the four ecosystems
where import silently produces nothing (`prek.toml`), or produces a command
that cannot run on a prek-only machine. The change is local to
`internal/infrastructure/importer`.

**Change.**

1. Read `prek.toml` with the TOML library already in `go.mod`
   (`go-toml/v2`, used for Cargo discovery). Read it into the same hook model
   as `.pre-commit-config.yaml`.
2. Emit a runner-neutral command that works on whichever machine runs the gate.
   The importing machine's tools must not decide it:
   - for `prek.toml`: `prek run --all-files`;
   - for YAML: `prek` if it is on `PATH`, otherwise `pre-commit`, each with
     `run --all-files`.

   A missing runner still fails closed as `missing-toolchain`.
3. Keep lifting local system test hooks into `test`, for both formats.
4. Add tests: table-driven unit tests over both formats, plus one e2e
   scenario. It imports, inits, commits with only prek on `PATH`, and asserts
   that a run without any hook fails, not merely exit 0. (Built in #558.)

   **Corrected 2026-12-26 (#566):** this asked for a note that lists the hook
   ids that ran. warden will not write that. It could learn them only from the
   text the tool prints, and a hook can print a line that looks the same, so
   the note would claim something warden did not observe. prek 0.6.2, pre-commit
   4.7.0 and Lefthook 2.3.3 offer no other output. Which hooks were *configured*
   is provable without it: the commit holds the configuration. A list in the note
   is worth another look when a tool reports its hooks in a way that a hook
   cannot imitate.

**Not in this step.** Staged-only runs (`run` without `--all-files`) wait for
P2 latency data. Chaining an existing prek shim is P1 step 3.

## Owner decisions

| # | Decision | Recommendation |
|---|---|---|
| D1 | Publicise "Prove they passed" before the skipped-step-recorded-as-passed and wrong-remote defects are fixed? | **No.** Fix both first. They contradict the claim directly. |
| D2 | Disclosure of the open gate defects in this public repository: private security advisories, or public issues? | **Private GitHub security advisories**, published with each fix release. |
| D3 | Should `init` offer to chain foreign hooks (prek, pre-commit, Lefthook, Git LFS), or keep refusing? | **Offer it, opt-in.** Refusing is safe but is the main adoption blocker, and Git LFS repositories cannot adopt without it. **Decided 2026-12-26**: opt-in, as `--keep-existing` ([ADR 0021](adr/0021-run-next-to-an-existing-hook.md)). |
| D4 | Should the default pre-push sequence keep built-in `review`/`intent`/`document` agent steps and the `credentials` detector? | **Remove them from the defaults** and keep them as recipes. Priority 5 says Warden orchestrates checks and does not perform them. Behaviour change: next minor, with a CHANGELOG "Changed" entry. **Decided in part (owner, 2026-12-25, #561):** the agent steps leave the defaults. Whether `credentials` leaves too is still open; until then it stays. |
| D5 | Should the P2 metrics log be on by default (local only), or opt-in? | **Decided 2026-12-26: on by default** ([ADR 0022](adr/0022-a-local-history-of-gate-runs.md)). It is local, never transmitted, kept in `.git/` and bounded in size, and it is needed for an honest corpus. |
| D6 | Order: P1 first step versus the P2 prerequisites (outcome truthfulness, remote targeting)? | **Do both in parallel.** The prek import is small and isolated. The truthfulness fixes gate the measurement and the public claim. |
