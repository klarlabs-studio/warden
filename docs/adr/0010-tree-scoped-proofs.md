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
     the run. The shell that runs the commands is included.
   - `platform`: `GOOS/GOARCH` of the warden that ran the gate.
   - `runner`: the runner identity the caller declared with `--runner`, which
     can be empty. The signer is bound as well, through `record_digest`.

   `commit_scoped` lists the run's steps that read commit metadata (decision
   5). It is recorded for transparency, and verify recomputes it.

5. **Commit-scoped steps never yield a reusable proof.** A step is
   commit-scoped when:
   - it is `rebase` or `credentials`;
   - it is an agent step;
   - it is `security-scan` in `delta` mode;
   - its command names `WARDEN_BRANCH`, `WARDEN_CHANGED_FILES`,
     `WARDEN_FILES_TOUCHED` or `WARDEN_LINES_CHANGED`;
   - its command runs a git command that reads history or refs (`log`,
     `describe`, `rev-list`, `rev-parse`, `show`, `merge-base`, and similar);
   - or `.warden.yaml` lists it under `commit_scoped:`.

   Every step in the gate counts as required. The issue offers a second option,
   rerunning those steps for C; that is left for later (#435). Refusal is the
   safe subset. The command-text checks catch the visible cases. A script that
   reads these variables or runs git internally must be listed under
   `commit_scoped:`. Listing a step there can only narrow reuse, so letting
   the committed config set it does not let a commit enable reuse.

6. **Verify.** `warden verify --commit C --proof-key tree --branch B --key K` first verifies C as usual.
   If C's own note verifies, that is the answer. Otherwise warden looks for a
   noted commit P with `tree(P) == tree(C)` and accepts its record only if
   *all* of these hold. Each failure is reported by name:
   - P's record attests P (evidence chain intact and bound to P), its
     signature verifies, and its signer is pinned (`--key`, `trusted_keys`).
     Tree reuse without a pinned signer is refused outright.
   - The record is local (not an external-run attestation), full-scope, and
     not itself a re-attestation.
   - The tree scope is present, its version is known, and its signature
     verifies under the record's key.
   - `tree_scope.tree` equals tree(C) and tree(P), as read from git.
   - The scope lists no commit-scoped step, and none of the steps in C's
     recomputed policy is commit-scoped.
   - The fingerprint equals the one warden computes for C on this machine.
     C's policy is resolved from the configuration committed at C, for the
     branch named by `--branch`, with the diff and risk the pre-push gate would
     compute for C against `<remote>/<branch>`. `--branch` is required. The
     tools are probed on this machine, the platform is this warden's, and the
     runner is the `--runner` passed to verify.

   The result names P as the proven commit (`proven_commit` in `--json`) and
   reports how the proof was reached (`proof_key: tree`). A rejected candidate
   is reported with its reasons, so that "refused" and "no proof" read as
   different outcomes.

7. **Re-attestation drops the tree scope.** The scope's signature binds the
   record digest, which re-attestation changes. A copied scope would read as
   tampered, and tree reuse of a re-attestation is refused anyway.

## Consequences

- A repo whose pre-push gate contains `rebase`, `credentials`, a delta
  `security-scan` or an agent step gets no reuse. warden's own gate is one of
  these. This is deliberate: those verdicts depend on the commit's history or
  diff. The run says why the scope is not reusable.
- The tool probe sees only the executable a command starts. It does not see
  what that executable starts in turn (`make` → `go`). It also does not see
  environment variables such as `GOFLAGS`, or a toolchain fetched at run time.
  The `runner` identity is the caller's lever for this: Kiln should derive it
  from its box config and toolchain pins, so a change there changes the
  identity.
- A proof is reusable only by a verifier on a matching platform with matching
  tools. In practice that is the box that made it. That is the intended use.
- `commit_scoped:` is a new `.warden.yaml` key. An older warden rejects a
  config that uses it, as with any new key: release first, then adopt it.
- `reattest` keeps its existing behaviour. It does not consult
  commit-scoped steps, which is now an inconsistency; see #436.
