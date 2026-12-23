# ADR 0017 — vee as an advisory reviewer in the `review` step

- Status: **Accepted (owner, 2026-12-23)**
- Date: 2026-12-23
- Issue: #524 (stage 2). Stage 1, vee on pull requests as a check that is
  not required, is #525.

**Recommendation, in plain words.**

- Bundle `vee` as a third agent preset beside `claude` and `codex`, so
  that `agent: { review: vee }` is one line in a product's `.warden.yaml`.
- Its result is **advisory**: findings are shown locally, the outcome is
  recorded in a separately signed review record beside the note, and it
  never fails the gate. Older wardens keep verifying every note, so there
  is no upgrade order.
- A review that did not happen is never shown as passed. No vee, no login,
  a rate limit, a time-out or an incomplete review each read as **not
  reviewed**, with the reason. That is never red and never hidden.
- Blocking is a later decision, made from measured numbers, by an
  amendment to this ADR.

## Context

The staged plan in #524 was agreed on 2026-12-22. Local trials since then,
with vee 0.2.0-alpha.5 and later and mostly Codex as the provider, every
finding checked by hand against the code (the first three in #524's
comments):

| Change | Time | Reported | Taken over |
|---|---|---|---|
| #523, first state | 96 s and 114 s | 7 | 6 |
| kiln#350 | 108 s | 5 | 4 |
| #523, after the fixes | 158 s | 11 distinct | 3 |
| kiln#350 at c3b21aa | | — | 1 real finding in older code, plus small points |
| kiln#350 at c7dbd74 | | 7 | 4 (1 serious) |
| kiln#350 at 0ccb9e1 | | 4 | 1 |
| mnemos#616 | | 8 | 7, in part or in full |
| mnemos#616, second round | | 9 | none blocking |
| mnemos#618 | | 5 | 3 |

- vee found real defects that a full review by hand had missed.
- Its precision fell when little was left to find, as in the later rounds
  of the same change.
- In the early runs almost every finding was rated critical (vee#154).
  With severity as the gate, those runs would have blocked mostly for the
  wrong reasons. vee#154 is closed: the fix (vee#157) is merged on vee's
  main, but it is **not in 0.2.0-alpha.6**. That release's tag is the
  commit just before vee#157, so the fix ships in the next release.

There is also one measured series. vee#132 replayed two known, public nox
vulnerabilities against their introducing commits: 48 model runs over 24
case reviews (2 cases, 4 instruction and effort arms, 3 repeats each),
with vee 0.2.0-alpha.6 and Codex (`gpt-6.2-sol`). Both defects were
reported in 12 of 12 runs, always as critical security. One case matched
its fixed label strictly in 12 of 12 runs; the other in 1 of 12, because
the runs anchored the same flaw at other lines. Its limits:

- two cases only;
- a regression check, not a statistic;
- unmatched findings counted, not judged (7 to 16 per run);
- the model's training cutoff not confirmed, and the advisories were
  published days before.

Together with the ten trials above, that is enough to start advisory, and
not enough to block: it says vee finds real defects, not how many of its
findings are false.

**What the `review` step does today** (#532). The step runs the agent's command
and calls the step passed when the command exits 0. The run reads
"review (claude) passed: <first line>", which records only that the agent
ran, not what it found. A vee review returns a structured verdict, and this
ADR does not let it be flattened into that same "passed".

**vee's contract.** This ADR relies only on vee's documented, versioned
interface:

- `vee review --base <ref> --output json` gives one versioned JSON document
  on stdout.
- Exit codes: `0` pass, `1` block, `2` incomplete or execution failure,
  `3` usage or configuration failure.
- A rate limit (HTTP 429, or an agent CLI's "usage limit") marks reviewers
  `rate_limited`, and the review is incomplete.
- Malformed provider output, a non-zero exit or a time-out also make the
  review incomplete.

## 1. The decision

### 1.1 A preset, not a dependency

- `vee` joins the bundled presets. The command is
  `vee review --base {base} --output json --gate`, with `{base}` the push's
  base (the note's `CoversFrom`).
- warden does not import vee. It parses vee's JSON by its schema id, and
  an unknown schema version reads as `not reviewed: unknown vee output
  <id>`, never as a pass.
- The repository's `.vee.yaml` defines the reviewers and the instructions
  (#525 adds warden's own). Each machine's user configuration names its
  provider.
- An explicit `agent_commands.vee` overrides the preset, as for every
  preset.

### 1.2 The advisory outcome

The step gets two new outcomes, beside `executed`, `cached` and `skipped`:

| Outcome | When | Gate |
|---|---|---|
| `advisory` | vee completed a review (exit 0 or 1) | pass |
| `not_reviewed` | anything else: vee missing, no login, rate limit, time-out, incomplete review, configuration error, unknown output | pass |

- **`advisory`.** The local summary line says so plainly, for example:
  "review (vee, advisory): 2 findings, 1 high; not a gate". The findings
  are printed with their file, line, severity and confidence. vee's own
  verdict (pass or block) is printed as **vee's verdict, advisory**, never
  as the step's. Counts and the verdict stay in the local output (§1.3).
- **`not_reviewed`.** The summary line says "review: not checked
  (<reason>)". The reason comes from a fixed set (`vee-not-installed`,
  `not-logged-in`, `rate-limited`, `timed-out`, `incomplete`,
  `configuration`, `no-credentials`, `unknown-output`), plus vee's own
  short reason where it gives one, redacted.
- **Visibility.** Both outcomes appear on every surface that shows steps
  today: the run output, the JSON, MCP and axi summaries, the TUI, and
  `feedback status`. `verify` and `doctor` show the review outcome beside
  the verdict. The `warden/gate` status description names only the
  outcome: "review advisory" or "review not checked", never counts.
- **Never red.** Neither outcome fails the gate in stage 2, whatever vee
  says. There is no retry into a rate limit: vee already stops a provider
  at its limit, and the step's retry chain does not apply to vee's exit
  `2`.

### 1.3 What the note records, and how it is signed

An AI review is not repeatable: the same change, model and prompt can
return different findings. So the note records **what was observed**, not
a claim that can be rechecked, and only what is safe to publish:

- the outcome (`advisory` or `not_reviewed`) and the reason;
- the vee version, and each reviewer's provider and model as vee reports
  them;
- the review key (§1.4);
- vee's review id and the digest of vee's JSON document.

**Not published:** the findings' text, the number of findings by
severity, and vee's verdict. Notes and the `warden/gate` status are public
in a public repository. "2 findings, 1 high" on a commit points at an
unfixed weakness before it is fixed. Counts and the verdict stay in the
run output and in vee's local store. *Option, not proposed:* a repository
could opt in to publishing counts, for example a private one that wants
them in its notes. That would need its own decision.

**Where it goes: beside the payload, signed separately.** The record is a
`review` field that sits **outside** the record's `SigningPayload`, as
`RunTimings` (#432) and `TreeScope` (ADR 0010) do. It carries its own
signature by the record's key, over a payload that binds the record's
digest, so it cannot be moved to another note. It is written whenever the
`review` step ran with the vee preset, profile or not.

- **An older warden** drops the field and verifies exactly what it
  verified before. No note becomes unverifiable, and there is **no
  upgrade order**.
- **A stripped review record** (removed by someone who can edit the note
  but not sign it) reads as "no review recorded", never as "passed". An
  unsigned or mis-bound record reads the same.
- **Under a compliance profile,** `StepOutcomes` (inside the payload)
  carries the `review` step's outcome as `advisory` or `not_reviewed`.
  These are new values of an existing field, so the signature still
  verifies everywhere. Conformance accepts only listed outcomes
  (`acceptedOutcomes`), so a required review is refused for both values,
  by today's warden and by older ones alike. No reading of an advisory
  review counts as a review.

The alternative of an unsigned record beside the note (like background
feedback) is rejected: anyone can write it. The alternative of a field
inside the payload is rejected too: it breaks every older verifier for no
gain, since the review decides nothing.

`verify` never counts an advisory review as a passed review: under a
`min-profile` or a policy that requires `review`, `advisory` does not
satisfy it (§1.6).

### 1.4 One review per change

- **The key** is the tree, the base tree, the vee version and the digest
  of the effective review configuration (`.vee.yaml`, the reviewer
  instructions and the provider/model per reviewer).
- **On one machine,** vee's own store already keeps reviews. warden reuses
  a stored review with the same key instead of running vee again, and
  records `advisory (reused review <id>)`.
- **Not across machines in stage 2.** A Kiln box gating a commit a
  developer already reviewed runs its own review, or reads `not_reviewed`.
  Taking a review over from another machine's note would add a trust path
  for little gain while the result is only advisory. *Later option:*
  take it over from a note signed by a trusted key with the same review
  key, decided together with blocking (§2).

### 1.5 Who pays which model limit

| Where the gate runs | Whose model and limit | Configured by |
|---|---|---|
| A developer's machine | the developer's own login: Codex (`codex_cli`) or Claude Code (`claude_cli`) subscription, or their own API key | the machine's vee user configuration (owner's note on #524: no key needed locally) |
| A Kiln box | the box operator's login or key on that box | the box's vee user configuration |
| CI (GitHub Actions, GitLab CI) | the organisation's API key, as a repository or organisation secret | the workflow (#525: `ANTHROPIC_API_KEY`) |

- warden never chooses a provider or a model, and never needs a key of its
  own. It records which provider and model reviewed.
- The reuse in §1.4 means a change is paid for once per machine.
- **What leaves the machine.** With `agent: { review: vee }`, every push
  sends the change (the diff, and the files vee's configuration names as
  context) to the provider configured on that machine. The product opts in
  with its `.warden.yaml`; the developer's own login, and so the
  developer's provider account, is what is used. Without a login nothing
  is sent, and the step reads `not_reviewed`.
- **A long review counts against the gate's time.** In the trials a review
  took 96 to 158 s. It runs in the parallel batch beside `test`, so on
  most repositories it adds little to the gate's total time. The preset's
  default limit is 5 minutes; past it, the step reads `not_reviewed:
  timed-out`.

### 1.6 Without vee, without a login, under a compliance profile

- **No vee on PATH:** `not_reviewed: vee-not-installed`. Not red.
- **No login, or no provider configured:** vee exits 2 or 3, and the step
  reads `not_reviewed: not-logged-in` or `configuration`. Not red.
- **`strict` profiles** require the `review` step to execute
  (`RequireExecution`) and allow only bundled agents with an allowlisted
  environment. For vee, that means:
  - its preset gets a documented environment allowlist, as `claude` and
    `codex` have: vee's own configuration variables, plus those of the
    provider it calls;
  - an advisory or not-reviewed vee review does **not** satisfy
    `RequireExecution`. Repositories under `strict` keep their current
    agent for the required review and may add vee beside it.

  Whether `strict` may later count a vee review is a stage-3 question.

### 1.7 Forks and runs without secrets

- **CI on a fork's pull request** gets no secrets. The warden gate in such
  a run reads `not_reviewed: no-credentials` and says so. It is not red,
  and not a pass.
- vee never runs on fork code with secrets: no `pull_request_target`, and
  no workflow that checks out a fork's head where a key is available.
  Model text and repository content are both untrusted input. #525's
  workflow already skips forks and Dependabot.
- **A fork contributor's own machine** uses their own vee login if they
  have one; otherwise `not_reviewed`. Nothing in the upstream repository
  asks them for a key.
- **Kiln running foreign code.** A Kiln run on a change from outside the
  repository runs without secrets. vee gets no login there and the step
  reads `not_reviewed: no-credentials`. vee never gets the box's own login
  for such a run, so a change it reviews cannot reach the operator's
  provider account through the review.
- **Stage 1 differs.** #525's pull-request check fails on purpose while
  the secret is missing, so a review never passes unseen. It is not a
  required check. The warden step, which runs on every push, must never be
  red for a missing credential, so it reports and moves on.

### 1.8 Rollout to the products

- Each product opts in with one line: `agent: { review: vee }`, plus its
  `.vee.yaml`.
- `extends:` reads only a local path, so there is no shared remote
  configuration. This ADR does not add one: a configuration fetched from
  elsewhere at gate time is a new trust anchor and needs its own decision.
- The shared parts live where they already can: the reviewer instructions
  as a template that a fleet PR copies (a script, one PR per product), and
  vee's trusted `.vee/policy.yaml` per machine for what must not be
  weakened.

## 2. When it may become blocking (stage 3)

Not before all of these hold, and only by an owner-approved amendment to
this ADR:

1. **Enough data.** At least 2 weeks and at least 30 reviewed changes
   across at least 3 products, each finding classified by hand as real,
   false alarm or duplicate.
2. **Precision.** Of the findings that *would* have blocked, at least 90%
   real. False alarms cost every developer a blocked push.
3. **Completion.** Fewer than 10% of reviews `not_reviewed` or incomplete
   on machines that have vee and a login.
4. **Agreement.** Only findings that two of three samples agree on
   (vee's `effort: medium`), at critical or high severity and at least 80%
   confidence. A single sample never blocks.
5. **Severity guidance released** (vee#154, closed; the fix, vee#157, is
   on vee's main but not in 0.2.0-alpha.6, so it ships in the next
   release): findings that need local access are rated as such. The
   numbers in 1 to 4 count only reviews made with a vee release that
   carries it.
6. **Cost and time measured** per review: seconds and model cost, by
   provider.

Even then:

- Blocking is per repository (`review: { mode: blocking }`), never a
  fleet default.
- **`not_reviewed` stays non-blocking** on developer machines, where a
  missing login must not stop a push. Where blocking is enforced (CI or
  Kiln with a key), a `not_reviewed` result is a failure to review, and
  the amendment decides whether it blocks.
- Taking a review over from another machine's note (§1.4) is decided
  then, if at all, because it would then decide a gate.

## 3. Consequences

- Every product can get a second read before a push without a key on the
  developer's machine.
- The note gains a separately signed advisory record that `verify` must
  never mistake for a review. Today's conformance check accepts only listed
  outcomes (`acceptedOutcomes`), so `advisory` and `not_reviewed` fail a
  required review by construction.
- **No upgrade order.** The record sits outside the payload (§1.3), so
  older wardens keep verifying every note. A product may turn vee on
  before its verifiers are upgraded; an older warden then simply does not
  show the review.
- A gate run on a machine with vee takes up to the review's time when the
  review is the slowest step.
- Model text and finding counts never enter the note; only the outcome,
  versions, ids and digests do.

## 4. Alternatives considered

- **vee as a hard dependency** (a library or vendored binary). Rejected:
  warden stays independent of vee, a Rust program with its own releases.
- **Map vee's verdict to the step's pass or fail now.** Rejected: the
  trials show block decisions mostly wrong on a second pass.
- **Treat `not_reviewed` as a failure.** Rejected for stage 2: it would
  turn every missing login into a red push, and teach people to disable
  the step.
- **Record the findings' text in the note.** Rejected: model text is
  untrusted, can carry injected content, and would be signed and
  published.
- **A shared remote configuration via `extends:`.** Out of scope (§1.8).
- **The review record inside the signed payload.** Rejected (§1.3): it
  breaks every older verifier, for a record that decides nothing.

## 5. Tests the change must have

- **e2e,** with a fake vee on PATH that emits vee's JSON and exit codes:
  - exit 0 and exit 1 each read `advisory` and pass, and the note's review
    record holds the outcome, the key and the digest, but neither the text
    nor any count, and the status description has no count;
  - exit 2 (`rate_limited`, incomplete), exit 3, a time-out, a missing
    binary and an unknown schema id each read `not_reviewed` with the
    right reason, pass, and print "not checked".
- **Unit tests,** each red first:
  - the review key changes with each of its parts;
  - same-machine reuse;
  - a Kiln or CI run without credentials reads `not_reviewed:
    no-credentials`, and the box's own login is not passed to vee;
  - a stripped, unsigned or mis-bound review record reads "no review
    recorded";
  - `strict` is not satisfied by `advisory`;
  - the environment allowlist for the vee preset.
- **Compatibility:** an older warden (v0.50.0) verifies a note carrying
  the review record exactly as before, and both it and the current `verify
  --min-profile` refuse `advisory` and `not_reviewed` for a required
  review.

## Decision record

- 2026-12-23: Proposed.
- 2026-12-23: Revised in review (#534): the review record is signed
  separately beside the payload, so there is no upgrade order; counts and
  the verdict stay local; no take-over across machines in stage 2; Kiln
  without secrets; what leaves the machine; vee#154 and vee#132 facts.
- 2026-12-23: Accepted (owner, 2026-12-23), as written in §1 to §5. The
  owner's reading guides stage 2: it is basically a command in warden's
  configuration that runs vee. Stage 2 is therefore a preset command plus
  an honest reading of its result, as small as possible, reusing the
  existing `agent` and `agent_commands` code; anything beyond that needs a
  reason in its pull request.
