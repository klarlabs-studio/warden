# ADR 0016 — Reuse a passed pre-push gate after the push itself failed

- Status: **Accepted (owner, 2026-12-23)**; §1.4, §1.5 and §1.6 **Accepted by
  the owner, 2026-12-26**
- Date: 2026-12-23
- Issue: #526 (part b). Part a, the line after a pass and the docs on long
  gates and SSH, shipped without this ADR (#527).

**Decision, in plain words: build it, narrowly.**

When a long gate passes and then git's push fails on a dropped connection,
`git push` again should not run the gate again. It should reuse that pass,
but only when warden can show the pass is this machine's, for exactly this
push, within the last hour, and that the note it wrote is still the note on
the commit. Anything less runs the gate, as today. Reuse skips a gate, which
is why it needs this decision.

## Context

git opens its connection to the remote before it runs the pre-push hook.
The connection sits idle while the gate runs, and a long gate can outlive
it. Seen on 2026-12-23:

- mnemos: an 18-minute gate passed and published its note and its
  `warden/gate` status, then `git push` exited 141 (SIGPIPE).
- vee: a push hung with `read from master failed: Broken pipe`.

Today the next `git push` runs the whole gate again. Since #527 the last
line of a pass says to push again if git's push then fails; it promises
nothing about reuse. Nothing in the
pre-push path skips steps for a commit that already carries a passed note:

- `cache:` is opt-in per step and keyed on declared input files;
- the predictive cache is pre-commit only;
- `already-full` (#521) keeps a run full, but still runs every workspace.

## 1. The decision

### 1.1 A gate-pass record

After a passing pre-push run whose note was written and whose push git
completes (no step rewrote the branch), or a run by hand (§1.4), warden saves a **gate-pass
record**: `domain.GatePass`, built like the predictive cache's record.

- **What it names:**
  - the commit and its tree;
  - the branch and the remote;
  - the **push base**: the remote branch's value the gate measured from,
    the note's `CoversFrom`;
  - a digest of the resolved policy that ran (steps, commands, matched
    rules);
  - the warden version and the digest of the warden binary;
  - the blob id of the note the gate wrote;
  - when it was recorded.
- **Signature:** it is signed with this machine's signing key. A purpose
  field, `warden-gate-pass`, keeps its signature from being read as a
  note's or a prediction's.
- **Storage:** `.git/warden/gate-passes/`, one file per branch, written
  atomically. Two racing writers cost a miss, never a false reuse.
- *Implementation note (#533 review):* the remote is named by more than
  its name. The pass also binds a digest of every URL git pushes to for
  it, as git resolves them (`git remote get-url --push --all`: `pushurl`
  over `url`, with `insteadOf` and `pushInsteadOf` applied). The per-user
  key is the same in every clone, so without the URL a pass for one
  destination would count for another after `git remote set-url`, or when
  a pass and its note are copied from another clone. Only the digest is
  stored, since a URL can hold credentials. A URL that cannot be read
  means no reuse.

### 1.2 When the next pre-push reuses it

Before the worktree is seeded, all of these must hold. Anything else runs
the gate as today.

1. **An exact match.** A stored record matches commit, tree, branch,
   remote, push base and policy digest. It is signed by this machine's
   key, verifies, was written by this binary and version, and is at most
   **1 hour** old.
2. **The same note.** The commit's note, read hash-verified, is still
   exactly the record's note blob.
3. **A full gate of this commit.** That note attests the commit, its
   signature verifies, it is signed by this machine's key, it is full
   scope, and it is neither re-attested nor an external-run attestation.

### 1.3 What a reused push does

- It runs no step and writes no new note. The note on the commit stays the
  first gate's, unchanged, so warden claims nothing it did not observe.
- It publishes the notes and the status again, as a pass does. Both are
  idempotent, so a note or status lost with the transport is retried.
- It exits as a pass that git completes, and says so: "gate passed at
  <time> for <sha>; reused, no steps run". `ReusedGate` carries the same in
  the JSON summary.

### 1.4 A gate run by hand

A pre-push gate that git did not start publishes nothing. git starts one by
handing it the list of refs it pushes; without that list the run is by hand.
It checks the commit, writes its signed note to `refs/notes/warden-local`,
keeps the commit with a ref under `refs/warden/local/`, and records a gate
pass that names that note's blob. It moves no branch, pushes nothing, opens
no pull request and posts no status, and says so. warden never pushes either
local ref.

A later push may reuse that pass under all conditions of §1.2, with one
difference: the note may be the one in `refs/notes/warden-local`. The push
then copies that note, byte for byte, to `refs/notes/warden` and publishes
it. It runs no step and signs nothing new. When `refs/notes/warden` already
holds another note for the commit, there is no reuse and the gate runs.

A step that rewrites the commit leaves the branch where it is: only a push
applies the rewrite. No note is written then, because the commit on the
branch is not the one that was checked.

`--publish` publishes the note and the commit from a run by hand, and never
a branch. `--attest-only` is unchanged: publishing the note is its purpose.

**Exit codes.** On a terminal, and with `--local`, a passed run by hand exits
0. Without a terminal it exits 4 (checks passed, provenance not published),
so that a script which relied on the note being published notices.

**When git started the gate but the list is empty,** two cases look the same.
There was nothing to push, for which git starts the hook too. Or the hook that
runs warden does not pass the list on: Lefthook does so only with `use_stdin:
true`, and a wrapper script may read it or have another stdin. git then pushes
the branch as soon as the hook exits 0, and the note would stay in the clone.
A third case is a branch that does not fast-forward: git leaves it out of the
list unless the push is forced. warden knows that git started it by
`GIT_PREFIX`, which a run by hand does not have, and asks the remote for its
branches:

- **HEAD is on a branch of `origin`:** exit 0, with a line saying that git named
  no branch, and that another branch pushed at the same time was not checked.
- **HEAD is not there, or `origin` cannot be asked:** exit 4, on a terminal too.
  git stops the push. The output names the cases and how to pass the list on,
  or, for a branch that does not fast-forward, how to force the push.
  The pass is kept, so the repaired push can reuse it.
- **`--local`:** exit 0, with a line saying that no note was published.

What this costs: a push of nothing now fails while a commit that is not pushed
is checked out. A git alias that runs `warden run pre-push` counts as started by
git, too; it needs `--local` or `--publish`. What it does not see: with HEAD on
the remote, another branch pushed through such a hook goes out unchecked, as
before; the line says so.

Publishing sends the anchors of the commits being published, not every
anchor in the clone.

### 1.5 A dry run

git starts the hook for `git push --dry-run` as for any push. It says so in no
argument, ref line or variable. warden therefore reads the command line of the
nearest `git push` among the processes that started it, at most 32 up, and
reads its options as git does. A walk that meets another warden gate first
stops there: the push further up is that gate's.

- **A dry run:** the gate runs as one by hand (§1.4). It publishes nothing and
  moves nothing, whatever flag the hook gives warden, and a pass exits 0. A
  stored pass is not reused, because reuse publishes. A hook kept with
  `--keep-existing` does not run: it may upload.
- **The command line cannot be read, or no `git push` is found:** the push goes
  on as before, and a line says that warden cannot see whether it is a dry
  run. Stopping it instead would stop every push on such a machine. The note is
  published too: it is a true proof of a commit that passed its checks, so a dry
  run that publishes it early harms nothing, while a note kept back would stop
  honest pushes at the merge.
- **Windows** (since 0.57): the same. A program that Git's shell runs by `exec` gets
  a new process there and the old one ends, so the walk to git meets processes
  that have ended. One that somebody still holds a handle to names its parent, and
  the walk goes on. If nothing is left of one, the walk breaks. That is the case
  above: the push goes on, and a line says so.
- **Systems other than Linux, macOS and Windows:** not recognised, and only
  documented. `git push --dry-run --no-verify` starts no hook anywhere.

### 1.6 A push that is gone

A gate belongs to the `git push` that started it. If that push is killed or
withdrawn, the gate must not go on alone and publish. warden therefore remembers
the git process (§1.5), with its start time, because process ids are reused.

- **It looks once a second** while it waits for a queue and while steps run. If
  git is gone, the wait and the steps end as with Ctrl-C.
- **It looks once more right before each publication:** before the note and the
  commit, before a push of its own, and before git's push goes on. If git is
  gone, nothing more is published and no pass is kept.
- **A process whose state cannot be read is not gone.** warden does not end a
  gate on a guess.
- **Not for `--attest-only`**, which is no part of a push. A gate by hand has no
  git to look at.
- **Windows** (since 0.57): the same, but only the step's own command is ended.
  What that had started can run on.
- **Systems other than Linux, macOS and Windows:** not recognised, and only
  documented.

What remains: git can end in the moment between the last look and the
publication.

## 2. An attacker with write access to `.git`, without the key

The signing key lives outside the repository, in warden's per-user config
directory (or in the SSH agent with an SSH signer). Assume an attacker who
can write anything under `.git` (objects, refs, notes, the gate-pass
files, hooks excepted, see §2.3), but cannot use the key.

### 2.1 What they cannot do

- **Forge or alter a record.** It is signed. Changing any field breaks
  the signature, and a record signed by another key does not match.
- **Make a record cover something else:** another commit, tree, branch,
  remote, push base or policy. Each is inside the signed record and must
  match exactly.
- **Make the gate's note say more.** Reuse needs the commit's note to be
  exactly the blob the record names. That note is signed by the key too,
  and the blob is read hash-verified, so replacing the bytes behind its id
  is refused.
- **Stretch reuse past the hour, or into another warden.** The age, the
  version and the binary digest are inside the record.

### 2.2 What they can do

- **Delete records, or replace the note with another.** Both mean no
  reuse: the gate runs again. This can only fail safe.
- **Replay a genuine record within its hour, for the very same push.**
  This reuses a pass that this machine really made, for exactly those
  inputs, which is what reuse is for. It cannot widen it.
- **Change the working tree or the checkout's `.warden.yaml`.** That
  changes the resolved policy, so the digest no longer matches and the gate
  runs.

### 2.3 Out of scope

Whoever can change `.git/hooks`, `core.hooksPath`, the git configuration,
the warden binary or the system clock controls every gate on the machine
already. That holds for the gate without this ADR. The same line was drawn
for `warden status publish` (ADR 0015): it trusts the local git
configuration.

## 3. Why the note alone is not enough

A note says that a gate passed for a commit, signed by a key. Reusing on
that alone would turn every noted commit into a skipped gate. The note does
not bind what a reuse must:

- **The policy.** Outside monorepo scopes, a note has no digest of the
  configuration it ran under. A changed `.warden.yaml`, a changed step
  command or another branch's rules would reuse a verdict on different
  checks.
- **The push.** A note is not bound to a branch or a remote. Pushing the
  same commit to another branch, or after the remote moved, is another
  gate.
- **This machine and this moment.** A note can come from another machine
  (signed by a trusted roster key and fetched), or be days old, from
  another warden or toolchain. Steps that depend on the environment
  (dependency fetches, the network, the clock) are not proven again by an
  old note.
- **That the gate just ran.** The record is this machine's statement that
  it ran this gate just now. The note is the lasting evidence. Reuse needs
  the first; it points at the second, unchanged.

Proof reuse from notes alone exists, for callers who choose it by flag
(ADR 0010's tree proof key, ADR 0012's merge results), never by
configuration in the commit under test. This ADR stays inside that line:
reuse of this machine's own fresh pass, never of a note.

## 4. Consequences

- A push that failed on its transport after a passed gate costs one fast
  retry instead of a full gate.
- A new local file type under `.git/warden/`. It is never published and
  never read by `verify`, doctor or Kiln.
- The record is warden-version-bound, so upgrading warden between the
  failed push and the retry runs the gate again.

## 5. Alternatives considered

- **Reuse on the note alone.** Rejected, §3.
- **Keep the connection alive during the gate** (warden pushing keepalive
  traffic over git's connection). git owns that connection; warden cannot
  reach it.
- **Push from warden after the gate, on a fresh connection.** That is the
  warden-performed push the gate gave up in #462; it would bring back exit
  3 and the force-push questions.
- **A longer time limit, or none.** Rejected: the record would outlive the
  retry it is for, and stale passes would carry into later work.

## 6. Tests the change must have

- **e2e:** the remote refuses the first push after a passed gate. The
  second `git push` lands the commit with no step run, and the note
  unchanged.
- **e2e:** the same commit pushed to another branch runs the gate.
- **Unit tests,** each red first. Each of these runs the gate:
  - a different push base, policy, binary or version;
  - a record older than an hour;
  - another signer;
  - a changed note blob;
  - an affected, re-attested or external note;
  - a step that rewrote the branch.
- **Attack cases:** a record with an altered field and a record signed by
  another key each run the gate.

## Decision record

- 2026-12-23: Proposed.
- 2026-12-23: Accepted (owner, 2026-12-23), as written in §1 to §6.
- 2026-12-26: §1.4 added and accepted (owner).
- 2026-12-26: §1.6 added: a gate ends with its git push. Accepted by the owner,
  2026-12-26.
- 2026-12-26: §1.5 added, an extension of §1.4 to dry runs. Accepted by the
  owner, 2026-12-26.
- 2026-12-23: Implementation notes from the review of #533, narrowing the
  decision, not widening it:
  - **Which key signs a pass.** Passes are signed and checked with this
    machine's own per-user key, whatever signs the notes. A checkout can
    select an SSH key for notes in `.warden.yaml`; whoever writes the
    checkout could name their own key there, so it must never sign a pass.
    Without a per-user key there is no reuse. The note itself is still
    checked against the note signer.
  - **Which commit a note binds.** The note, and so the pass, binds the
    commit the gate checked. If HEAD moved after the checks, nothing is
    written and the push stops.
  - **When reuse is not offered.** Only for a push git is making (its hook
    input names the tip), never for a cancelled run, never with
    `--proof-key` or a runner id, and only when a profile's trace
    requirement for declared agents still holds for this push's signals.
  - **What the pass names.** The note this run wrote (same run id and
    signature), not whatever note is read back.
  - **Which destination.** A digest of every URL git pushes to for the
    remote, not only the remote's name (§1.1).
- 2026-12-27: With the `warden.runnerCommand` setting (ADR 0010), a plain push
  records a tree scope and may still be reused. A note with a scope is reused only
  if the setting is still there and the program prints for that commit what it
  printed for that gate. An explicit
  `--proof-key tree` or runner id still gets no reuse.
