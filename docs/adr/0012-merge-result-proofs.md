# ADR 0012 — Merge-result proofs: attest the commit update-branch makes

- Status: **Accepted**
- Date: 2026-12-18
- Issue: #446, the warden half of klarlabs-studio/kiln#208 (option 1, the
  owner's go on 2026-12-18). The consumer side is kiln ADR 0016. Builds on
  [ADR 0010](0010-tree-scoped-proofs.md) §1 and §5.

## Context

A pull request is gated by warden's signed pre-push attestation of its head H.
When the base B moves and branch protection requires the branch to be up to
date, `gh pr update-branch` makes a merge commit M on the forge, with parents
`[H, B]`. No note covers M, so whoever verifies M (Kiln, a CI provenance gate)
runs the whole gate again. In a merge train every position pays that run, and
the local attestation of H is wasted.

Tree reuse (ADR 0010) does not help:

- tree(M) is a new tree. No noted commit has it.
- Tree reuse binds a fingerprint and a runner identity, so a proof made on a
  developer's machine never matches a verifier's box.

What a verifier already trusts without a fingerprint is the commit key: a
signed, full-scope note by a pinned key, for exactly that commit. "Whoever
holds a pinned key ran the full gate on exactly this commit, wherever it ran."

M differs from a commit warden can build itself only in commit metadata. If
warden builds M′ = merge(H, B) with parents `[H, B]` and git's merge tree, and
gates M′, then M and M′ share their tree, their parents and therefore all of
their history. Only the commit id, message, author, committer and dates differ.

## Decision

1. **A caller flag, never a config key.** `warden run pre-push --merge-result
   <remote>/<base>` gates the merge result instead of HEAD. As with ADR 0010
   §1, nothing in `.warden.yaml` turns it on, so the commit under test cannot
   ask for it.

   The run:
   - refuses a `<remote>` other than the gate's own (`origin`), before it
     fetches anything. The note and the merge ref are published there, and a
     verifier looks for them there; a base on another remote would put the
     proof where nobody looks. `<remote>/<base>` must also form a ref git
     accepts (`git check-ref-format`);
   - fetches `<base>` from `<remote>`, so M′ is the merge the forge would
     make now;
   - does nothing, and exits 0, when HEAD already contains B: update-branch
     makes no merge and HEAD's own note covers the branch;
   - builds M′ with `git merge-tree --write-tree H B` and `git commit-tree -p H
     -p B`, with the message a forge writes (`Merge branch '<base>' into
     <branch>`). No branch, index or working tree moves. If the merge
     conflicts, nothing is attested and the run exits 1;
   - runs the full pre-push gate on M′ as an attest-only run of that commit
     (`Settings.Commit`): its worktree is seeded at M′, its configuration is
     the one committed at M′ (the checkout's is H's), its diff is measured
     from M′ as a push of M′ to the branch would measure it, and the record is
     bound to M′. The worktree exposes no installed dependencies from the
     checkout (`node_modules` and the like): those were installed for H, and
     M′ carries the base's lockfiles. Its steps get the tree alone, as a fresh
     CI checkout does. **A merge-result run must install its own
     dependencies**: a JavaScript repository whose `test` relies on the
     host's `node_modules` (say `vitest run` with no `npm ci` before it)
     fails the M′ gate. That failure is closed, not open: M′ is not attested,
     and the verifier runs the gate itself. It never passes on packages M′
     does not specify. Such a repository makes the step install first
     (`npm ci && vitest run`), or does not use `--merge-result`. No drift
     against the checkout is recorded, because none of it was used. A step that
     rewrites the tree is refused, as under
     `--attest-only`. No commit status or PR comment is posted for M′: no forge
     builds it;
   - publishes the note with the notes, and M′ itself as
     `refs/warden/merge/<M′>`, checked. A verifier fetches that ref to read
     M′'s tree and parents. Kept locally, it also stops gc from collecting the
     commit the note sits on.

   It does not gate or push HEAD. HEAD is the pull request's head, which the
   ordinary pre-push gate already proved when it was pushed. The run is for
   the moment the base moves, which is after that push. A git hook cannot pass
   a flag, so the run is always a direct invocation by the caller.

   Exit codes are a pre-push run's: 0 attested (or up to date), 1 rejected by
   the gate or a conflict, 2 a bad invocation (a base on another remote),
   4 passed but not fully published (the note or the ref), 75/78 the
   machine. That includes what stops the run before any gate: a base that
   cannot be fetched is 75 (retry), a checkout with no branch head
   (detached, unborn) is 78.

2. **The record format does not change.** M′'s note is an ordinary
   commit-bound `RunRecord` for M′. Nothing in it says "merge result", and no
   field is added. Everything the equivalence needs (trees and ordered
   parents) is in git objects, and verify reads those itself instead of
   trusting a claim in the note. An older warden therefore verifies M′'s note
   as exactly what it is, a proof of M′, and never lends it to anything.

3. **The equivalence verify.** `warden verify --commit C --proof-key
   equivalent --key K` first verifies C as usual: if C's own note verifies,
   that is the answer (`proof_key: commit`). Otherwise warden considers the
   noted commits P whose tree is tree(C), and accepts P's record only when
   **all** of these hold, naming every failure:
   - P's record attests P (chain intact, bound to P), its signature verifies,
     and its signer is pinned with an explicit `--key`. The roster of the
     checkout under test is not accepted, as for the tree key;
   - it is a local run (not external), full-scope, and not a re-attestation,
     and it records no dependency drift (`dependencies_drifted`): a run on
     installed packages the lockfiles do not specify says nothing about M;
   - tree(C) == tree(P), read from git;
   - C and P have the same **ordered** parent lists, read from git, and C has
     exactly two: `[head, base]`. Swapped parents, a squash, or an octopus are
     refused;
   - the base parent is on the anchor's first-parent line (ADR 0010 §5: the
     remote's default branch, `<remote>/HEAD`, else `/main`, else `/master`),
     so a crafted "base" cannot stand in for the reviewed branch;
   - no step that P's run ran is commit-scoped (§4) in C's configuration
     **or** the base parent's. The base's counts so that a pull request cannot
     drop an entry or rewrite a command the base made; a list can only narrow.

   Trees, parents and the anchor's line are read with
   `--no-replace-objects` and with git's graft file pointed at the null
   device, so neither a replace ref nor `info/grafts` in the verifier's clone
   can make git show another commit, or other parents, in C's or P's place. The note is read once
   per candidate, and the record lent is the one judged. Every candidate is
   judged, so each refusal is reported even when another candidate is lent.

   There is no fingerprint and no runner identity: the trust is the commit
   key's. `--branch` and `--runner` are refused with this key, and so are
   `--range`, `--allow-external`, `--require-external`, `--requirements`,
   `--container-steps` and `--min-profile`.

   The JSON names `proven_commit` and `proof_key: equivalent`. Refused
   candidates are listed under `tree_refusals` with every reason, so "refused"
   reads apart from "no proof". `--exclude C1,C2` rules out candidates the
   caller has rejected for reasons warden cannot see (a note the remote does
   not hold), reported as `excluded by the caller`, as #443 proposes for the
   tree key. Exclusion only narrows.

4. **Commit-scoped, narrowly.** Unlike tree reuse, warden's built-in steps
   that read history or the diff (`rebase`, `credentials`, a delta security
   scan, agent review) and scripts reading `WARDEN_BRANCH` or
   `WARDEN_CHANGED_FILES` stay valid: M and M′ have the same parents, so the
   same history, the same diff against the base, and the same branch. What
   differs is the commit's own id, message, author and dates. A step reads
   those in one of two ways:
   - **visibly**: its command line runs git on anything but the worktree.
     Every git subcommand outside the worktree-only set ADR 0010 §5 uses
     (`diff`, `status`, `ls-files`, `ls-tree`, `grep` and a few more) counts,
     with or without a declaration, and the equivalence is refused. That
     includes `git rev-parse HEAD`, `git log -1` and `git describe`, and it
     also includes history reads that would give M and M′ the same answer,
     such as `git log origin/main..HEAD` or `git merge-base`. warden reads
     the command line, not what the command prints, so it cannot tell the
     two apart; a gate with such a command does not get this key. (An
     earlier draft of this section called history reads valid without that
     exception: for a configured command they are not.)
   - **opaquely**: a script, a make target or a test reads them where the
     command line does not show it (`make check` stamping `git rev-parse
     HEAD`). warden cannot see this. Such a step must be listed under
     `commit_scoped:`.

   This is the residual: an opaque step that reads the commit's metadata and
   is not declared is lent from M′ to M. Its verdict on M′ (a stamp of M′'s
   id, a lint of M′'s message) is reported for M, whose id and message warden
   never saw. ADR 0010 §5 refuses every opaque step unless declared
   `tree_safe:`; this key does not, because M and M′ share everything but
   that metadata and such steps are rare in a gate. A repository whose gate
   has one declares it, or does not use this key.

### Pinning the note object

`--proof-key equivalent --note-object <oid>` judges exactly one note object,
as for the tree key (ADR 0010, Decision item 8; kiln#239). warden reads it from the
object store and reads no candidate's note from the ref. The commit's own note
does not answer, but a signature on it that does not verify still refuses. The commit
the record names is the only candidate, and every check above is made on that
record. `--exclude` still applies: a pinned object of an excluded commit is
refused. The result names the object as `proven_note`.

## Threat model

The question is what a proof of M′ lets anyone claim about a commit that was
not gated. The equivalence lends a proof only across commits that share their
tree and parents, so the verdict covers exactly the content and history that
were checked. What follows asks who could abuse that.

**Someone who controls H (a pull request author, untrusted code).**

- *Forging a proof.* A note is accepted only under a pinned key. An author
  without one can write notes and `refs/warden/merge/*` refs, and every one is
  refused (`not signed by a pinned key`). The refs carry no trust: they make
  objects reachable, nothing more.
- *Getting their run signed by a pinned key.* As for tree reuse (ADR 0010 §6),
  the fork exclusion rests on the key and only on the key: a consumer must
  never sign a run of untrusted code with a key it pins. Nothing in this ADR
  changes that, and Kiln's precondition from ADR 0010 stands.
- *Steps that tell M′ from M.* H's tree is under the author's control, so a
  test in it could read the commit message or committer and pass only on
  warden's M′. That buys nothing the author did not already have: a tree that
  author controls can make its tests pass outright, on any commit, and the
  gated pre-push run of H trusts that tree just as much. What protects the
  base branch is review of the tree, not the commit key. The equivalence adds
  no new trust in H's content; it only lends the verdict of a gate the
  operator ran to a commit with the same content and history. The accepted
  limit is honest steps that read commit metadata: visibly, which warden
  refuses on its own, or opaquely, which `commit_scoped:` must cover (§4).
- *Dropping a `commit_scoped:` entry.* C's configuration is H's merged with
  B's, so a pull request could delete an entry, or rewrite a command that
  visibly reads the commit into one that does not. The base parent's
  configuration is read too, so it cannot drop either from the base.
- *A crafted base.* An author can make C = merge(H, X) with a branch X posing
  as main. P would need the same parents, so the operator would have had to
  gate exactly that merge. Even then, X is not on the anchor's first-parent
  line, and the equivalence is refused. This keeps the claim to what it is
  for: "the update of this pull request against the reviewed branch".
- *Swapping parents.* `[B, H]` is a different first-parent history (it reads
  as the pull request merged into the base, not the base into the pull
  request), so the ordered comparison refuses it, even though the tree is
  the same.
- *Racing the base.* If B moves between the gate and update-branch, the forge
  merges a different base. The parents differ, so nothing is lent. It costs
  a run, never a wrong verdict.

**Someone who controls the operator's box (the machine holding a pinned
key).**

- They can already sign a record for any commit directly, so a merge-result
  proof gives them nothing a commit-key proof does not. Compromise of a
  pinned key is the same incident with or without this ADR: rotate the key,
  and refuse its notes.
- They could build an M′ that differs from what the forge will make, a
  different merge tree for instance. Verify compares trees read from git, so
  that M′ never stands for the forge's M.
- The checkout's installed packages are theirs to choose, and they are not
  used: M′'s worktree exposes none of them (§1), and a record from a run that
  did use drifted packages is refused (§3).

**Someone who controls the verifier's box or its clone.**

- Trees and parents are read from the clone's object database, with replace
  refs and grafts ignored (§3), so a `refs/replace/*` entry fetched into the
  clone, or an `info/grafts` file, changes nothing. A run that can write the clone's object database itself
  can still make verify see what it chooses. That is the residual Kiln
  records as kiln#241, and it is not specific to this key: the commit key
  reads the same objects. Kiln checks the trees and parents again itself and
  pins the base on its own view of the remote (`remoteref`).
- Verify reads the notes ref, and the note can change after verify read it.
  Within one verify the record lent is the record judged (§3). Kiln binds the
  exact note object it lent (kiln#213/#240); warden naming
  that object in its output is kiln#239's request and applies to this key as
  it does to the tree key.

**What is out of scope.** A SHA-1 collision of tree or commit objects; the
forge itself building a merge other than git's (a different tree is refused,
never accepted); and the content of the base branch, which the gate checks
like any other content.

## Consequences

- A merge-train position whose head was gated locally, and whose merge result
  was attested against the current base, costs a verifier no gate run after
  update-branch. If the base moves again first, nothing matches and the
  verifier proves the merge. The operator's merge-result run therefore
  belongs after the previous position merged, which is the train's order.
- The operator pays one extra gate run per position (the merge result), on
  their own machine, instead of the verifier paying one on its box.
- Git's merge and the forge's must produce the same tree. A difference (a
  rename detection setting, another merge strategy) is a refusal, never a
  wrong reuse.
- `refs/warden/merge/*` accumulates one ref per attested merge result. Like
  the anchors under `refs/warden/attested/*`, warden does not prune them.
- `--merge-result` and `--proof-key equivalent` are flags, not config keys:
  no `.warden.yaml` changes, and an older warden reading a repository that
  uses them notices nothing.
- A release-branch base works for the run, but the verify honours only a base
  on the remote's default branch. That matches ADR 0010's anchor, and it is
  the narrow claim this ADR exists for.

## Alternatives

- **Gate H and M′ in one run.** It doubles every push's cost, and in a merge
  train the base moves after H was pushed, which is exactly when only M′ is
  needed.
- **Tree reuse with the merge tree recorded on H's note.** A local
  fingerprint never matches a verifier's box, and H's record would judge a
  tree that is not H's.
- **Mark the record as a merge result.** A field in the signed payload would
  make every such note unverifiable for older wardens (ADR 0003, ADR 0010 §2),
  and it would be a claim where git objects are evidence.
- **Relax branch protection's up-to-date rule.** That moves the risk to the
  base branch, and it is the owner's call on repository settings, not this
  ADR's.
