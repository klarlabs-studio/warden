# Publishing the gate verdict where CI cannot run

The [provenance gate](ci-provenance-gate.md) makes an un-gated commit fail a
required check. It assumes something on the forge can run `warden verify`.

Sometimes nothing can. A private repository past its Actions spending limit
does not fail its jobs — it never starts them. Every job reports `failure`
with zero steps executed, and because those jobs are required checks, every
pull request is permanently blocked. The gate still ran on the developer's
machine, still wrote a signed note, still proved exactly what it always proved.
It just has no way to say so.

Setting `status.enabled` lets warden report its own verdict as a **commit
status** after a passing push:

```yaml
# .warden.yaml
status:
  enabled: true
```

A commit status is not an Actions job. It costs no minutes, runs no runner, and
is posted through the `gh` CLI already used for pull requests — so warden holds
no token of its own.

## Requiring it is a deliberate change

The default context is **`warden/gate`**, and it has to be a name warden alone
writes.

The first attempt published under `Warden provenance` — the `warden-verify`
action's job name — on the theory that branch protection matches a required
check by name and does not care what satisfied it. That is wrong, and the
measurement is worth keeping: GitHub holds a commit status and a check run as
**separate entries** even when they share a name, and a required check passes
only when *every* entry under it passes. The green status simply appeared
beside the Action's red check run, and the pull request stayed blocked.

So make it its own check and require it:

```
Settings → Branches → main → Require status checks to pass
  warden/gate
```

While Actions cannot run, that is the required check. The jobs that cannot
start keep reporting failure, so remove them from the required list for as long
as the outage lasts — leaving them required is what blocks every pull request
regardless of the code. Note down what you removed: putting it back is the
first step of [turning this off again](#turning-it-off-again), and that list
is the only record of what "back" was.

Override the context if you want a different name:

```yaml
status:
  enabled: true
  context: "gate"
```

## What it does and does not claim

The gate run publishes only what this machine did, and only after the gate
passed *and* the push succeeded. A failing gate publishes nothing — there is no
state in which warden reports success for a commit it did not clear.
`warden status publish` (below) is the one other producer, and it posts only
for a note a full gate wrote and a key you pin signed.

The description names the steps that ran (`warden gate passed (test, lint,
security-scan)`), because "passed" on its own invites a reader to assume checks
that were never configured.

The status is **a pointer, not the evidence**. The evidence is the signed note,
and `warden verify` remains the thing that checks it. Anyone with push access
can post a status saying anything; nobody without the signing key can produce a
note that `warden verify` accepts. Treat the status as what unblocks the merge
button and the note as what you would audit.

## Ordering

The forge refuses a status for a commit it has never seen — `No commit found
for SHA` — and when git is completing the push, the branch has not reached it
at the moment the gate finishes. So warden first pushes the commit under its
anchor ref (`refs/warden/attested/<sha>`), checks that this worked, and only
then publishes. If the remote refuses that ref, warden says so and does not
call the forge:

```
gate passed but its commit status was NOT published: the commit could not be
made reachable on origin (<reason>).
```

This was found the honest way: two repositories reported a passing gate while
the status silently 422'd, because the publish had been relying on a bulk
anchor push that is best-effort and deliberately silent about failing.

## Failure is a warning, never a rollback

The push has already happened by the time the status is posted. If the forge
refuses — no `gh`, no auth, a 403 — warden warns:

```
gate passed but its commit status was NOT published: <reason>.
This commit will read as ungated to branch protection until it is.
```

and exits successfully. A reporting failure never unwinds a push that already
succeeded, for the same reason a pull-request failure does not.

## Reading it from a program

A warning is for a person. So a runner can see a missing status without
parsing one, a passing run that was meant to post `warden/gate` and did not
also prints one line of its own (ADR 0015 §1):

```
warden: status=not-published reason=<reason>
```

`<reason>` is always one of these words, never the forge's own output (which
can quote a token); the warning beside it keeps the detail:

| Reason | What happened |
|---|---|
| `note-not-published` | the note did not reach the remote, so no status was posted for it |
| `forge-unavailable` | no `gh` on this machine |
| `anchor-push-failed` | the commit could not be put on the remote (see [Ordering](#ordering)) |
| `post-failed` | the forge refused or failed the post (auth, permission, network) |

The exit code does not change. In the pre-push hook, a non-zero exit after a
passing gate would make git abort the push it is about to complete, which is
worse than the missing status.

The line is printed only when a status was meant to be posted: never with
`status.enabled` off, and never for a run of a named commit (`--commit`),
which posts no status by design. A partial gate that posted `pending`
([monorepo mode](monorepo.md)) posted its status, so it prints no such line.

The MCP run summary carries the same under `status`, for every run that was
meant to post one: `{"state": "success"}`, `{"state": "pending"}` or
`{"state": "not-published", "reason": "post-failed"}`; `warden axi
run-trigger` does likewise. Both the line's wording and the reasons are a
contract, pinned by tests.

## Posting the status for an existing note

Sometimes the note reached the remote and the status did not: the post failed
(the `status=not-published` line above), or a runner republished a note after a
failed publication. A full gate rerun fixes it, at the cost of the whole gate.
`warden status publish` posts the status from the note instead (ADR 0015 §2):

```
warden status publish --commit <full sha> --key <fingerprint> \
  [--retired-key <fp>@<last_signed>] [--min-profile standard] \
  [--remote origin] [--trusted-anchor <full sha>]
```

It posts `success` only when all of this holds, and otherwise names every
check that refused and posts nothing:

- **The repository is the remote's.** The status goes to the repository the
  fetch URL of `--remote` names (`owner/name` on an ssh or https host), named
  explicitly to `gh`, never `gh`'s own default. A URL it cannot map is refused,
  and so is one that git's `url.<base>.insteadOf` would rewrite a second time
  when handed back to git: the note must come from the repository the status
  goes to.
- **The note is the remote's.** It reads the remote's `refs/notes/warden`
  (`git ls-remote`), fetches that notes commit into a private ref of its own
  (`refs/warden/private/…`, unique per run, deleted on every way out), and
  reads the note for the commit hash-verified. The checkout's own
  `refs/notes/warden` is never read or written.
- **The note is a full gate of this commit,** signed by a key you pin with
  `--key` (or a retired key pinned with `--retired-key`, within its bound), as
  `warden verify --key` judges it. Refused: an affected-scope note (a partial
  check), an external CI-run attestation, a re-attested note, and a merge
  result (the remote holds `refs/warden/merge/<sha>`; a sign, not a proof, as
  anyone who can push can delete it). `--min-profile` is applied as `verify`
  applies it. The roster in the checkout is never read: the checkout may be
  the change under test.
- **`status:` comes from main, not the commit.** Enabled and the status name
  are read from the remote default branch's current tip, fetched fresh and
  read hash-verified, or from `--trusted-anchor`. A pull request cannot turn
  status on, or rename it to another required check. When the commit asks for
  another name, the status goes under main's and the command says so. If the
  tip cannot be fetched, it refuses; it never falls back to a local ref.

It trusts this machine's git configuration (`url.<base>.insteadOf`,
`core.sshCommand`, hooks): whoever controls that controls every git command
run here, so the command does not guard against it.

It writes nothing to the remote: no anchor ref, no notes. If the forge does not
know the commit, the forge refuses the status and the command says so.

After posting, it reads the remote note again. If the note changed, is gone,
cannot be read again, or the remote now holds `refs/warden/merge/<sha>`, it
posts `error` under the same name ("the warden
note changed while the status was posted") and exits 1. If that post fails
too, the `success` stays: the command says so, naming the commit, the status
name and the note's new state, and never retries. Overwrite it by hand or with
a gate run.

Once the `success` post has started, an interruption (Ctrl-C, SIGTERM) no
longer stops the run: the post may already be on the forge, so the re-read
and any `error` post still happen, each under its own 30-second limit. Only a
definite 4xx answer is a refusal. A post cut off before the forge answered,
or failed without one (a 5xx, a lost connection), is reported as **unknown**:
the note is read again, `error` is posted only if it changed, and otherwise
the command exits 1 saying a success that landed is right. A success whose
outcome was unknown can still reach the forge after that `error` post, and
then stands as the latest status; the command cannot see it, so check the
commit's statuses or run the command again. Every network call
before the post has a time limit too (two minutes each), so a remote that
hangs cannot hang a CI job.

A remote URL can carry a token (`https://user:<token>@host/…`). The command
never repeats it: not the URL, and not git's or ssh's own words about it,
which are scrubbed of the URL's credentials before they reach a message.

| Exit | Meaning |
|---|---|
| `0` | posted, and the remote note was unchanged after posting |
| `1` | a check refused (nothing posted); the forge refused; the note changed after posting; or the post's outcome is unknown |
| `2` | bad invocation |

The status still trusts the credential that posts it: anyone who can post a
commit status can post `warden/gate` without warden. The command adds a path
that checks before it posts, not a guarantee that a green `warden/gate` was
posted by it.

## Turning it off again

This is a workaround for a forge that cannot run your checks, and it is off by
default because it writes to a surface other people read as CI. When Actions
work again, turn it off — but not by starting with `status.enabled`.

The Action does **not** post the same check under the same name. It posts
`Warden provenance`, its job name; warden posts `warden/gate`, and the section
above is the record of why those had to differ. So `warden/gate` is a required
check that nothing but warden writes. Drop `status.enabled` while it is still
required and every pull request blocks forever, with all its other checks
green and nothing on the page naming the missing one — the same permanent
block this document exists to get you out of, arrived at from the other side.

Take branch protection down first, in this order. At no point is a check
required that nothing can post:

1. **Put back the Actions checks you removed** — the list you noted down when
   you made `warden/gate` required.
2. **Open a throwaway pull request and watch them pass.** Restoring them is a
   claim that Actions works again; this is the only step that checks it. If
   the jobs still report `failure` with zero steps, the outage is not over —
   stop here and change nothing else.
3. **Remove `warden/gate` from the required list.** Until now it was the only
   thing holding the branch; after step 2 the Actions checks are.
4. **Now drop `status.enabled` from `.warden.yaml`.** Warden stops posting a
   status nothing requires any more.

Steps 3 and 4 are in that order for one reason: reverse them and there is a
window — however short — where `warden/gate` is required and no longer
published, which blocks every pull request opened during it.

Nothing here touches the signed note. `status.enabled` only ever controlled
the pointer; the evidence is written on every passing gate either way, and
`warden verify` reads it the same before and after.
