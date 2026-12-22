# ADR 0015 — `warden status publish`: post the gate status for an existing note

- Status: **Accepted as "not yet"** (2026-12-22, by the owner on #519): the
  first step in §1 is built now; §2 is kept as the design to use if the count
  justifies it
- Date: 2026-12-22
- Issue: #517. Kiln side: klarlabs-studio/kiln#200 (follow-up to kiln#188).

**Recommendation, in plain words: do not build this yet.** The command would
not give anyone a power they lack today, so it is safe enough if built the way
§2 below says. But nobody can yet say how often it would be used. A failed
status post is invisible: warden exits 0 with a warning, and Kiln's ledger
records the run as a success. Over the last 281 runs of six Kiln boxes, no run
failed on publication and none could be seen failing on the status. So the
first step is to make a missing `warden/gate` status visible: have the run say
so in its output and in Kiln's ledger. Count it for a few weeks, and build this
command (as §2 specifies) only if the count shows the reruns it would save
are worth a second way of producing a required status. If the owner prefers
to build it now, §2 is the design to build.

## Context

`warden/gate` is a commit status that repositories make **required** in branch
protection. Today exactly one thing posts it: the gate run that pushed the
note itself (`application/runner.go`). The run posts only when it published
provenance, it was not a named-commit run, the commit's `.warden.yaml` has
`status.enabled: true`, and a forge is available. It first pushes the
commit's anchor ref so the forge knows the commit, then calls
`gh api -X POST repos/{owner}/{repo}/statuses/<sha>`. A failure at either
step is a **warning**; the run still exits 0.

When the note is on the remote but the status never landed, there is no way
to post the status except a full gate rerun. Two cases cause this:

- the status call failed after the note was pushed (the warning above);
- a runner republishes an existing trusted note after a failed publication
  (kiln#188), and that path does not post statuses. That is why Kiln
  refuses to republish for any repository with `status:` enabled (kiln#200).

#517 proposes `warden status publish --commit <sha> --key … [--retired-key …]`.
It would verify the note, check that the remote holds the same note, and
post `success` under the configured context.

## 1. The alternative: do not add it

**What a full rerun costs today**, read from the Kiln ledgers of the six boxes
(`kiln status --json --list=100`, 281 runs, 2026-12-18 to 2026-12-21):

| Repositories | Full gate run, median | p90 | A reuse that skips the gate |
|---|---|---|---|
| 5 that require `warden/gate` and set `status.enabled` | 2.0 to 9.4 min | 3.2 to 12.6 min | not used for these (kiln#200 refuses) |
| 1 without `status:` (the largest suite) | 26.9 min | 35.2 min | 5 s median |

The repositories are private, so they are not named here.

**How often the case arises is unknown, and the ledger cannot tell:**
- **Note-publication failures:** 0 of the 281 runs ended in warden's exit 4
  ("checks passed, publication incomplete").
- **Status failures:** these cannot be seen at all. The run exits 0 with a
  warning, so the ledger records a success while `warden/gate` is missing,
  and the only symptom is a pull request that waits.

So the price of not adding the command is an unmeasured number of reruns at
2 to 13 minutes each, plus pull requests that wait silently until someone
notices. The silent wait is the larger problem, and it does not need this
command: it needs the missing status to be reported.

**First step, built now (the decision):** make the case visible, without
changing the run's exit code.

- **Not through the exit code.** In the pre-push hook, warden's status post
  happens while git is still waiting to complete the push. A non-zero exit
  after a passing gate would make git abort the user's push: the gate passed
  and the note is published, but the commit never lands. That is worse than
  the missing status, and it hits every developer, not just a runner. The
  existing exit 4 ("checks passed, publication incomplete") stops pending
  pushes for exactly that reason, and it is used only for the note.
- **Instead, warden** prints one machine-readable line when `status.enabled`
  is set and no status was posted (for example
  `warden: status=not-published reason=…`), beside the existing warning,
  and includes the same in its JSON result. The exit code stays 0.
- **Kiln** checks for itself, as it already checks for the note because
  warden exits 0 when the note push fails (kiln `NotePublication`, kiln#79).
  After a passing gate in a repository with `status:` enabled, it reads the
  commit's statuses from the forge. If `warden/gate` is not `success`, it
  records the run under its own ledger cause. Kiln's token can already read
  statuses, so this needs no new credential.

That costs little, breaks no push, and it turns this ADR's open question into
a number.

## 2. The design, if it is built

### 2.1 What a stolen or over-scoped forge token gains

Nothing it does not already have.
- The command posts with the same credential the run uses: `gh`'s login on
  the machine, or the runner's token. A credential that can post
  `repos/{owner}/{repo}/statuses/<sha>` can already post `warden/gate`
  `success` on any commit, directly, without warden.
- A commit status is not bound to the program that posted it; branch
  protection checks the context name and the state, nothing else.
- So the command adds no capability to a token. What it adds is a **path that
  checks before it posts**, for callers who hold such a token and want to
  post only what a note proves.

What `warden/gate` is worth therefore depends on who holds that credential,
today and with this command alike. The ADR records this, because the command
makes the status easier to post and a reader may assume it made it harder to
forge.

**The command must not widen the credential it needs.** It posts one
status and makes **no git writes**. Unlike the run, it does not push an anchor
ref: if the forge does not know the commit, the forge refuses the status, and
the command reports that (see §2.3).

### 2.2 The same note on the remote: read how, and from which URL

The status goes to one repository; the note must be checked in that same
repository.
- `gh` fills in `{owner}/{repo}` from its own default-repository setting and
  the remotes. warden pushes notes to `--remote`. In a fork checkout, those
  can be **two different repositories**: notes in the fork, the status on
  upstream, or the other way round.
- The command therefore resolves the target repository once, from the remote
  URL of `--remote` (default `origin`), and posts with an explicit `--repo
  <owner>/<repo>`, never `{owner}/{repo}`. It refuses a remote URL it cannot
  map to a forge repository.

Reading the remote note:
1. `git ls-remote <remote URL> refs/notes/warden` gives the notes commit id.
2. Fetch that commit into a private ref (never into `refs/notes/warden`,
   which may hold an unpublished local note).
3. Read the note for `<sha>` from it hash-verified, as `ReadNote` reads notes
   since #460.
4. The note **blob id** must equal the blob id of the note the verify judged.

Equal ids mean the same bytes, so the status mirrors exactly the claim the
forge's readers can fetch.

### 2.3 The race between checking and posting

Between the check and the post, someone with push access can replace the
remote note, and a status, once posted, outlives any note. The run has the
same race after its own push. The command narrows it and reports what it
cannot close:

1. Check (§2.2, §2.4), then post `success`.
2. Read the remote note again. If its blob id changed or the note is gone,
   post `error` under the same context, with the description "the warden
   note changed while the status was posted". The latest status per
   context wins, so the branch is blocked again. The command exits non-zero.
3. **If the `error` post in step 2 fails too** (the forge is unreachable, the
   credential was revoked between the two calls, or a rate limit), the
   `success` from step 1 **stays**: the branch reads as gated for a note that
   no longer says so. This is the worst case, and the command can only report
   it. It exits non-zero with a message that names the commit, the context
   and the remote note's new state, and says the posted `success` is stale and
   must be overwritten by hand or by a gate run. It never retries by posting
   `success` again. Posting `pending` before step 1 would not help: the
   `success` that matters is the one step 1 posts.
4. A note replaced **after** step 2 is not caught. That is the same limit
   the run has today, and the reason doctor and `verify --range` read notes,
   not statuses. The status is a pointer, never the evidence.

### 2.4 Which notes count: scope, profile, re-attestation

The status must say what a **full** gate run of this commit would say. The
command posts only when `warden verify --commit <sha> --require-signed --key …`
validates the note, and in addition:

- **Affected scope** (`Scope` present and not `FullScope()`): refused. A
  partial check is not a gate.
- **External run** (`IsExternal()`, ADR 0003): refused. It is a weaker claim,
  and `verify` already refuses it by default.
- **Re-attested** (`ReattestedFrom` set): refused. It vouches for this commit
  through another commit's run, and that is a reuse decision for its caller
  (ADR 0011, ADR 0013), not a gate of this commit.
- **Profile:** the description names the note's profile, if any.
  `--min-profile` is passed through to verify, so a caller that requires a
  profile does not get a status for a weaker note.
- **Named-commit runs** (merge results, ADR 0012) are on no branch. The run
  never posts for them, so the command refuses them too.

**An inconsistency this exposes in the run** (to fix separately, not here):
today the run posts `success` for an **affected-scope** run. It only adds
"partial check" to the description, and branch protection reads only the
state. The command must not copy that. The run should post `success` only for
a full-scope note, or post under a separate context for partial runs.

### 2.5 A retired key's note

Accepted only when the caller pins it with `--retired-key
<fp>@<last_signed>`, under the same rules as verify (#501, #503):
- **Within its bound:** the bound is `last_signed` or an ancestor of it, read
  over hash-verified objects.
- **Never from the checkout's roster:** pins replace the roster.
- **An unrelated retired key alone vouches for nothing.**

A note the retired key signed within its bound was a real gate under a key
that was trusted then, so posting its status is the same claim the run would
have made. Past the bound it is refused, like any untrusted signer.

### 2.6 Who decides the status name: not a commit from a fork

The run reads `status.enabled` and `status.context` from the **commit's own**
`.warden.yaml`. That is acceptable for the run, because the person whose
credential posts is the person who wrote the commit. It is **not** acceptable
for this command, which a runner calls with the repository's credential on
commits other people wrote:
- A pull request from a fork could set `status.context: "ci / Test"`, the name
  of another required check, and the trusted credential would turn that check
  green.
- It could also set `status.enabled: true` in a repository that never
  turned it on.

So the command reads `status:` from a **trusted base**, as `trusted_keys` and
`tree_safe:` already are (#440):
- **Default:** the remote's default branch, the anchor reuse verifies use.
- **`--trusted-anchor <commit>`:** for callers that pin the base, like the
  proof keys (#460).

It refuses when the base does not enable `status:`. When the commit's own
context differs from the base's, it posts under the base's and says so. It
never posts under a name only the commit asked for.

### 2.7 Exit codes

| Exit | Meaning |
|---|---|
| 0 | the status was posted, and the remote note was unchanged after posting |
| 1 | a check refused; the command names which one and posts nothing |
| 1 | the forge refused the status |
| 1 | the note changed after posting (`error` was posted) |
| 1 | the note changed and posting `error` failed too: the `success` stays, and the message says so (§2.3) |
| 2 | bad invocation |

A caller that retries needs the exit code, not a warning.

## Consequences

- **Accepted as "not yet":** the next change is the visibility step in §1,
  on both sides (warden's output and JSON result, Kiln's ledger). This ADR is
  revisited with its numbers.
- **If built later:** Kiln's republish (kiln#200) can serve repositories with
  `status:`. A missing status then costs one verify, a `git ls-remote`, a
  fetch and one API call, instead of a 2 to 13 minute gate. `warden/gate` has
  a second producer; its trust still rests on the credential (§2.1), as
  before.
- The visibility step in §1 leaves warden's exit code unchanged on purpose: a
  non-zero exit from the pre-push hook after a passing gate would abort the
  user's push.
- The inconsistency in §2.4 (the run posting `success` for an affected-scope
  run) was filed as #520 and fixed in #521: a partial gate now posts
  `pending`.

## Alternatives considered

- **Kiln posts `warden/gate` itself after verifying.** Same trust (§2.1), but
  the verification would live outside warden and drift from `verify`. Not
  preferred.
- **Rerun the gate (today).** Always correct, costs 2 to 13 minutes per case
  in these repositories, and the case is currently invisible.
- **Post a status from the note only, without the remote check.** Rejected:
  the status would mirror a claim the forge's readers might not be able to
  fetch.
- **Read the status name from the commit.** Rejected for this command (§2.6).

## Decision record

- 2026-12-22: Proposed.
- 2026-12-22: Accepted as "not yet" by the owner. The visibility step in §1
  is built now; the command in §2 is not. §2 stays as the design to build if
  the count of missing statuses justifies it. #517 stays open.
