# ADR 0010 — Tree-scoped proofs: a signed claim beside the record

- Status: **Accepted**
- Date: 2026-12-15
- Issue: #431 (Throughput milestone; the warden half of klarlabs-studio/kiln#191, part of kiln#190)

## Context

A proof is a signed `RunRecord` in `refs/notes/warden`, bound to one commit by
`commit_sha`, which sits inside the signed payload. That binding is the core
invariant: `verify` accepts a record for commit C only when `rec.Attests(C)`.

Commit binding costs Kiln a full gate run whenever a new commit has a tree
byte-identical to one it has just proved. The common case is the push to
`main` after an up-to-date merge: the merge commit's tree is the PR head's
tree. On netrun that is about 20 minutes per merge.

`reattest` already relocates a proof to a tree-identical commit, but it is a
repair tool. It does not look at the environment the proof was made in, it
does not know which steps read commit metadata, and it writes a note. Kiln
needs a read-only question that it can ask before admitting a run: "does an
existing proof cover C?"

Two facts make a tree-identical proof unsafe to reuse without more checks:

1. **The verdict depends on more than the tree.** It also depends on the
   effective policy (which can differ between branches through `rules:`), on
   the toolchain and platform that ran the steps, and on who ran them.
2. **Some steps read the commit, not the tree.** `rebase` reads the remote
   branch. `credentials` reads the change's diff. A `delta` security scan
   reads a base. An agent step reviews the diff. Every shell step is handed
   `WARDEN_BRANCH` and `WARDEN_CHANGED_FILES`, and can run `git log` or
   `git describe`. A pass on P says nothing about what these would say for C.

## Decision

1. **Opt-in, and only by the caller.** The proof key is `commit` (the default)
   or `tree`. It comes only from a command-line flag: `warden run --proof-key
   tree` records a tree scope, and `warden verify --proof-key tree` accepts
   one. Nothing in `.warden.yaml` turns tree mode on, so the commit under test
   cannot enable reuse for itself. Kiln passes the flag from its own trusted
   box config. Without the flag, nothing changes: no new field in the note, no
   new check, the same verify result.

2. **The note carries `tree_scope`, outside `SigningPayload`.** This follows
   ADR 0009. An older warden drops the field and verifies the same bytes it
   always did, so the note stays a valid commit-bound proof of P for every
   verifier. Because an older warden ignores the field, it never reuses the
   proof for C. It reports C as having no note, which fails closed. We did not
   put the scope inside the payload: that would make every tree-scoped note
   fail signature verification for any warden older than this one, including
   when the note is verified only as a proof of P.

3. **The tree scope has its own signature**, by the record's key, over
   `"warden-tree-scope-v1\n" + JSON{record_digest, tree_scope}`.
   `record_digest` is the SHA-256 of the record's `SigningPayload`, so the
   scope is bound to every signed byte of exactly one record. It cannot be
   moved onto another note, and editing any signed field voids it. The context
   prefix keeps this signature in its own domain, apart from the record and
   timings signatures. Only warden's in-process ed25519 key signs a scope. An
   SSH signer can need a touch per signature (ADR 0009 §3), so with one the run
   writes no scope and says so. Tree reuse is then unavailable for that repo.

4. **What the scope binds.** `tree` is the commit's tree as git reports it.
   `fingerprint` has these parts:
   - `warden_version`: a different warden may judge the same policy
     differently.
   - `policy_digest`: the digest of the *resolved* policy (steps, commands,
     agents, auto-fix budgets, approval, timeouts, caches, writes, profile,
     execution and security-scan settings, matched rules, and the digest of the
     whole merged configuration), with the risk class removed. The risk only
     acts through the rules it matches, and those are bound. Every in-tree
     script and config file is covered by `tree`.
   - `tools`: for each executable a step's command starts, the name, the path
     it resolved to on `PATH`, and the SHA-256 of that binary, as observed by
     the run. A command word that is not a literal name (`$GIT`, `$(…)`) is
     not probed: it is opaque (decision 5). Shell builtins (`read`, `printf`,
     …) are not executables and are not probed. The probe reads past shell keywords (`exec`, `if`, `then`,
     `while`, `!`, `time`, `command`) and assignments. It also reads past
     executable wrappers (`env`, `timeout`, `nice`, `nohup`, `xargs`,
     `stdbuf`, `ionice`) and their options: each wrapper is recorded together
     with the command behind it. The shell that runs the commands is included.
   - `platform`: `GOOS/GOARCH` of the warden that ran the gate.
   - `runner`: the runner identity the caller declared with `--runner`. It is
     **required and must not be empty**, on `run` and on `verify`. It is the
     only cover for what the probe cannot see: tools a tool starts (`make` →
     `go`), environment such as `GOFLAGS`, and a toolchain fetched at run time.
     An empty identity would match any other empty one, so warden refuses it.
     The signer is bound as well, through `record_digest`.

   **Kiln precondition.** The runner ID Kiln passes must be a hash of the box
   config, the toolchain pins and the relevant environment, so that any change
   to them changes the ID and voids reuse. A hand-picked stable name such as
   `kiln/netrun` does not meet this. kiln#191 implements it.

   `commit_scoped` lists the run's steps that read commit metadata (decision
   5). It is recorded for transparency, and verify recomputes it.

5. **Commit-scoped steps never yield a reusable proof, and detection fails
   closed.** Every shell step is handed `WARDEN_BRANCH` and
   `WARDEN_CHANGED_FILES`, and can read git history. A step whose command
   warden cannot see into could therefore pass on a feature branch and fail
   on `main` with no visible sign. A script that runs stricter checks only on
   `main` is the example. So a step is commit-scoped when:
   - it is `rebase` or `credentials`;
   - it is an agent step;
   - it is `security-scan` in `delta` mode;
   - `.warden.yaml` lists it under `commit_scoped:`;
   - its command names `WARDEN_BRANCH`, `WARDEN_CHANGED_FILES`,
     `WARDEN_FILES_TOUCHED` or `WARDEN_LINES_CHANGED`;
   - its command runs any git subcommand outside a short list that reads only
     the worktree, the index or HEAD's tree (`diff`, `status`, `ls-files`,
     `ls-tree`, `grep` and the like). An alias, or `git` with no subcommand,
     counts. Global options and their arguments (`-C dir`, `-c k=v`,
     `--git-dir x`, …) are skipped to find the subcommand. Keywords and
     wrappers are skipped as for the probe, so `exec git log` and
     `env X=y git log` count;
   - **unless declared `tree_safe:`**, its command is opaque, anywhere in the
     line. Opaque means:
     - a path (a script in the tree);
     - a task or build runner (`make`, `just`, `task`, `mage`);
     - a package-manager script (`npm`, `pnpm`, `yarn`, `npx`, `bun`,
       `deno`);
     - a shell or interpreter (`sh`, `bash`, `python`, `node`, …);
     - `.`, `source`, `eval` or `trap`;
     - `go run` or `cargo run`;
     - a command word that is not a literal name: `$GIT`, `${GIT:-git}`,
       `$(…)` or backticks.

     Command substitutions are also read as commands of their own, as is the
     target of `find -exec`/`-execdir`/`-ok`. `xargs` is read through as a
     wrapper.
   - **unless declared `tree_safe:`**, it is a custom step with no command,
     which runs an external `warden-step-*` binary that is handed the branch
     and the diff.

   **Test and build runners are trusted, not inspected.** `go test`,
   `cargo test` (including any `build.rs`), `pytest`, `uv run`,
   `poetry run`, `bundle exec` and their like count as direct executables,
   yet they run code from the tree. That code can read git history or the
   `WARDEN_*` context like any script. warden does not look inside it. It
   trusts these steps to depend only on the tree, and the tree hash binds
   exactly that code. A test or build that reads git history (a version
   stamp from `git describe`, a changelog check) or reads `WARDEN_BRANCH` /
   `WARDEN_CHANGED_FILES` **must be listed under `commit_scoped:`**. This is
   the repo author's responsibility, exactly as it is for a step's command.

   `tree_safe:` is the repo author's assertion that an opaque step reads only
   the tree. It lifts only the opaque default. It never overrides
   `commit_scoped:`, a built-in classification, or a command that visibly
   reads the commit. A step cannot be in both lists. In an `extends` chain the
   child's list replaces the base's rather than accumulating, so no file
   inherits assertions made about commands it may have redefined. The key
   sits in the tree that P and C share, and its effect is in the policy
   digest. It cannot turn reuse on: only the caller's flags do that.

   **Declarations are read from the trusted base (#440).** `tree_safe:`
   widens reuse, so the commit under test must not be able to grant it to
   itself. Otherwise a pull request could add `tree_safe: [script]` for a
   script that reads git history and get its proof reused. The same reasoning
   is why `trusted_keys` and the forge policy are read from a range gate's
   base. When verify decides which steps are commit-scoped:
   - a step is tree-safe only if C's configuration **and** the trusted base's
     list it, **for the same command**. A declaration is an assertion about a
     command. It does not cover a command that a change put in its place.
   - `commit_scoped:` is the union of both lists. A change can narrow reuse,
     and it cannot drop an entry the base made.
   - the **anchor** is the reviewed side the bases are measured from. For
     `verify` and `reattest` it is the remote's default branch
     (`<remote>/HEAD`, else `/main`, else `/master`). It is **never** the
     branch under test: `--branch` names the policy to resolve, not a trusted
     side, and an author's earlier push to a feature branch is the change
     itself. A repository whose default branch has another name must say so
     with `git remote set-head <remote> <branch>`; with none of the three
     refs there is no anchor and no declaration is honoured. Only a ref that
     does not exist falls through to the next: any other git failure allows
     no reuse. For `verify --range` the anchor is the gate's own BASE, the
     side its `trusted_keys` and forge policy already come from, so a
     release-branch gate is judged by its release branch. That is only as
     trustworthy as BASE: a range gate means something when BASE is a
     protected branch. A push gate of a feature branch uses the author's
     previous push as BASE, and its declarations are the author's own.
   - every commit whose reuse is at stake has a **base**: the newest commit
     of the anchor's **first-parent line** that it contains (where its
     history meets the reviewed line), or, for a commit on that line, its
     first parent (the line before the commit landed). A commit that reached
     the anchor only through a merge's second parent is not on the line: its
     own parents are the merged branch, so its base is where that branch
     forked. Otherwise a PR landed as `merge(B, X)` would make X's base its
     own first commit P1, and a same-tree sibling of X forks at P1 too.
     Those commits are C
     **and** the commit whose proof or verdict C would use (P, the carried
     original). A declaration must hold at **every** base. This is what stops
     a series from vouching for itself. After a rebase-merge of P1 (adds the
     declaration) and P2, C2's parent C1 carries P1's declaration. P2's fork
     point does not, so C2 is refused, before and after the push.
   - a commit with no base has no trusted side: it shares no history with the
     anchor, it is a root commit, or the anchor does not exist (a clone
     without the remote's branches). No `tree_safe:` is then honoured, and the
     refusal says which of these it was.
   - a base whose configuration cannot be read (invalid YAML, a broken
     `extends` chain) refuses reuse outright.

   Every refusal that comes from a declaration not being honoured names the
   base that refused it, beside the commit-scoped step it leaves.

   The default branch is the only anchor outside a range gate, on purpose. A
   feature branch's earlier pushes are the change itself, not a reviewed
   side. The cost is that a single-commit `verify` of a release-branch commit
   honours only declarations the default branch makes too, and a CI checkout
   that fetches a single branch and sets no `<remote>/HEAD` honours none.
   Range gates use their own base and have no such cost.

   The fingerprint is still computed from C's own configuration, because it
   has to equal what the prover recorded from the same tree. Only the
   commit-scoped classification uses the bases. The run's notice that its
   proof is "not reusable" comes from the same code as verify (the runner
   asks the service). A runner without that code honours no declaration in
   its notice. The scope's recorded `commit_scoped` list still reflects the
   commit's own declarations; it is for transparency, and verify recomputes.

   **Accepted limit.** A declaration about a script stays valid when a later
   change edits the script. The tree binds the new script, but nobody
   asserted anything about it. Keep `tree_safe:` to scripts whose changes are
   reviewed: that is the repo author's job, as it is for `commit_scoped:`. A
   test documents the limit (`TestTreeSafeFromBase_EditingADeclaredScriptKeepsReuse`).

   Every step in the gate counts as required. The issue offers a second option,
   rerunning those steps for C; that is left for later (#435). Refusal is the
   safe subset. Listing a step under `commit_scoped:` can only narrow reuse.

6. **Verify.** `warden verify --commit C --proof-key tree --branch B --key K` first verifies C as usual.
   If C's own note verifies, that is the answer. Otherwise warden looks for a
   noted commit P with `tree(P) == tree(C)` and accepts its record only if
   *all* of these hold. Each failure is reported by name:
   - P's record attests P (evidence chain intact and bound to P), its
     signature verifies, and its signer is pinned with an explicit `--key`.
     The `trusted_keys` roster of the checkout under test is not accepted.
     Tree reuse without a pinned signer is refused outright.

     **The fork exclusion rests on the key, and only on the key.** The record
     carries no trust or fork marker. "A fork's run is never eligible" holds
     only if a run of untrusted code (a fork PR, or any job without a
     trusted base) is never signed with a key the verifier pins. The
     consumer has to guarantee this. Kiln must sign untrusted runs with a key
     that is not pinned for reuse, or not sign them at all. Recorded on
     kiln#191.
   - The record is local (not an external-run attestation), full-scope, and
     not itself a re-attestation.
   - The tree scope is present, its version is known, and its signature
     verifies under the record's key.
   - `tree_scope.tree` equals tree(C) and tree(P), as read from git.
   - The scope lists no commit-scoped step, and none of the steps in C's
     recomputed policy is commit-scoped, with C's `tree_safe:` and
     `commit_scoped:` judged against the trusted base (§5, #440).
   - The fingerprint equals the one warden computes for C on this machine.
     C's policy is resolved from the configuration committed at C, for the
     branch named by `--branch`, with the diff and risk the pre-push gate would
     compute for C against `<remote>/<branch>`. `--branch` and `--runner` are
     required. The tools are probed on this machine, the platform is this
     warden's, and the runner is the `--runner` passed to verify.

   The result names P as the proven commit (`proven_commit` in `--json`) and
   reports how the proof was reached (`proof_key: tree`). A rejected candidate
   is reported with its reasons, so that "refused" and "no proof" read as
   different outcomes.

   Candidates are tried in the order git lists notes, and the first that
   qualifies is lent. A caller can rule candidates out with `--exclude`, for a
   reason warden cannot see: kiln#216 excludes a proof whose note never
   reached the remote, which nobody else could check, and asks again so a
   published proof of the same tree can stand instead. An excluded candidate
   is reported as `excluded by the caller`. Exclusion only narrows reuse and
   never touches the commit's own note. One `--exclude` serves the tree and
   equivalent keys alike; each exclusion is read hash-verified (#456). With a
   pinned `--note-object` (kiln#239) the only candidate is the commit the
   note attests, so excluding it lends nothing; it never falls through to
   another note.

7. **Re-attestation drops the tree scope.** The scope's signature binds the
   record digest, which re-attestation changes. A copied scope would read as
   tampered, and tree reuse of a re-attestation is refused anyway.

8. **A pinned note object (kiln#239).** A caller that lends a proof reads
   P's note from its own notes ref before the verify and again after it, and
   lends the object it read. Without a pin, the checks above run on whatever
   `refs/notes/warden` names *during* the verify. A gate, or a process a gate
   left behind, can point the ref at another trusted, signed note for P and
   back again in between. Both notes pass the commit-key checks the caller
   makes on its own object. Only one of them matches this machine's
   fingerprint and runner. The caller would then lend the other, whose tree
   scope was never judged: a fingerprint or runner downgrade.

   `warden verify --proof-key tree --note-object <oid>` closes this. warden:
   - reads that object from the object store, ignoring replace refs;
   - reads it once and hash-verifies it. Its bytes must hash to the id, in
     the repository's object format, or it is refused. git does not check a
     loose object when it reads it: a process that can write `.git/objects`
     can put another signed note's file under the id's path and restore it
     afterwards. Without this check, warden would judge that other note
     while reporting the pinned one as `proven_note`. The same holds for a
     forged pack index that maps the id to other bytes, and for an
     annotated tag's id, which `cat-file blob` peels to the note it names.
     `verify -h` says `hash-verified` in the `-note-object` text, so a
     caller can refuse a warden that does not check before running it.
     Each verdict that ran the check reports `proven_note_hash_verified:
     true` in `--json`, set from the id recomputed from the bytes read. A
     caller lending a pinned proof should require that field;
   - accepts only a full object id that names a blob holding a run record.
     An abbreviation, a revision, a missing object or anything that is not a
     record is an error, not a refusal;
   - does not fetch notes, and reads none for a candidate from the ref. The
     commit's own note does not answer: the caller asked whether this object
     stands for the commit. It is still read for one check: a signature on
     it that does not verify is evidence of tampering, and refuses as it
     does unpinned;
   - takes as the only candidate the commit the record names. The name is
     read from the blob, so it must be a full lowercase object id (`HEAD^`
     or `main` would mean whatever that name is at verify time), and it must
     name a commit, not a tag that peels to one. That commit must be another
     commit, in this repository, with the same tree, read from git ignoring
     replace refs and grafts. Otherwise the object is refused as a
     candidate, with the commit it names;
   - makes every check in §6 on that object's record.

   The result names the object (`proven_note` in `--json`). It names the
   object judged, not one any ref or remote holds. The caller requires
   `proven_note` and `proven_commit` to equal what it lends. The
   pin does not replace the caller's own checks of the ref before and after,
   or of what the remote holds. It binds warden's tree-scope verdict to the
   object those checks are about. `--proof-key equivalent` takes the same
   flag with the same meaning (ADR 0012).

## Consequences

- A repo whose pre-push gate contains `rebase`, `credentials`, a delta
  `security-scan` or an agent step gets no reuse. warden's own gate is one of
  these. This is deliberate: those verdicts depend on the commit's history or
  diff. The run says why the scope is not reusable.
- The tool probe sees the executables a command line starts, wrappers
  included. It does not see what they start in turn, environment variables
  such as `GOFLAGS`, or a toolchain fetched at run time. The required `runner`
  identity covers these, which is why §4 makes its derivation a Kiln
  precondition.
- Failing closed costs reuse in repos whose steps are `make` targets or
  scripts until they declare `tree_safe:`. That is the intended trade: a
  wrong `tree_safe:` is an explicit statement somebody committed, while a
  wrong guess by warden would be silent.
- A proof is reusable only by a verifier on a matching platform with matching
  tools. In practice that is the box that made it. That is the intended use.
- `commit_scoped:` and `tree_safe:` are new `.warden.yaml` keys. An older
  warden rejects a config that uses either, as with any new key: release
  first, then adopt them.
- `reattest` did not consult commit-scoped steps when this was written.
  ADR 0011 (#436) closes that: a re-attestation carries only tree-scoped
  verdicts.
- 2026-12-27: The caller can also be the clone's own git config,
  `warden.runnerCommand`. It is read with `git config --local`, never from the
  repository's files. It is one absolute path to a program, without arguments, and
  the program may be in no worktree of the clone: the change a proof is for must
  not choose the runner it was proven on. No link on the way to it may be there
  either. What the program reads by itself is not seen, and a step that can write
  `.git/config` is not kept out: it can make git itself start programs. The runner id is a digest of the program's output, asked before and after
  the steps, each time in a checkout of the commit made for that alone. The output itself is not kept or shown.
