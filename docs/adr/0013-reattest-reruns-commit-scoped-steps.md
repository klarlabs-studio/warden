# ADR 0013 — A re-attestation re-runs the commit-scoped steps

- Status: **Accepted** (2026-12-20, by the owner on #478, as revised for its review)
- Date: 2026-12-20
- Issue: #435 (ADR 0011 §1, the owner's target on #436). Throughput milestone.

## Context

ADR 0011 made `warden reattest` honest about commit-scoped steps (ADR 0010
§5): when the relocated run had any, the note names them in `not_rechecked`
and `verify` refuses it. The owner's decision on #436 set the target: carry
the tree-scoped verdicts, **re-run the commit-scoped steps against the new
commit**, and write a note only if they pass. Until then every squash merge
in a repository with such a step (most of them, since opaque steps count
until declared `tree_safe:`) costs a full gate run.

ADR 0012 already lets the runner gate a named commit that is on no branch:
`Settings.Commit` with `AttestOnly` seeds the worktree at that commit, loads
the configuration committed there, and binds the note to it. What is missing
is running only some steps, measuring their diff from the right base, and a
record that combines the carried verdicts with the re-run ones.

Two facts shape the design:

1. **The re-run's diff base cannot be the one a push uses.** A push measures
   its diff from the merge base with `<remote>/<branch>`. For C, a squash
   commit already on `main`, that is C itself: the diff is empty, and
   `credentials`, a delta `security-scan` or an agent review would pass on
   nothing. The verdict would be vacuous and would look like a real one.
2. **The re-attester's trust is now required.** A plain relocation needs no
   trust: every fact in it can be checked (a signed original, two trees). A
   re-run is a new validation, and only a trusted signer can vouch for it.

## Decision

1. **When.** `warden reattest` (single and `--all`) computes, for C:
   - **R(C)**, the steps C's own change requires: C's policy resolved from
     the configuration committed at C, **with its rules re-matched against
     C's diff from `recheck_base`** (§2) and the risk that diff gives. It is
     never taken from P's `steps_run`. A push that touched only docs matched
     only P's low-risk rules, and the squash C can contain paths those rules
     would never have required (kiln#276's class). ADR 0011 §3's "no rule
     is re-matched" is replaced here for rechecked notes;
   - **S**, the steps of R(C) that are commit-scoped, classified as verify
     does (ADR 0010 §5, ADR 0011 §3: the configuration at C, the
     declarations of the trusted bases of C and of P);
   - **T**, the steps P's run recorded as passed that are not commit-scoped.

   Every step in R(C) must be in T or in S. A step C requires that P never
   ran, and that is not commit-scoped, is refused: reattest writes nothing
   and names it. If S is empty and R(C) is within T, nothing changes from
   today's relocation. Otherwise, with warden's in-process key on the trust
   roster and the conditions of §2 met, it re-runs S against C; it writes a
   note only if every step in S passes. If a step fails or cannot run, it
   refuses and writes nothing. Without such a key it writes nothing (ADR 0011
   §2). ADR 0011's partial note (`not_rechecked`) is no longer written; verify
   keeps refusing the ones that exist.

2. **Preconditions on P's proof.**
   - **Read hash-verified, pinned by object id** (#455, #457, #442): P's note
     is read once through the hash-verified note path, by the blob id the
     notes ref held at the moment of the read. That id is recorded in the
     note (`source_note`), and every check runs on that object, never on a
     second read of the ref.
   - **A matching tree scope is mandatory.** P's record must carry a valid
     ADR 0010 tree scope (signature, `record_digest`, `tree == tree(C)`), and
     its fingerprint must equal the fingerprint warden computes for C on the
     machine doing the recheck: warden version, the resolved policy digest,
     the tools a step starts (path and hash), the platform, the declared
     `--runner` (required, not empty), and the digest of the operator's
     global configuration warden reads (ADR 0010 §4 extended: a scope
     version that binds the operator configuration; an older scope version
     is refused). A verdict carried to C is reused only from the environment
     that would produce it now. P's `security-scan` run with an old scanner
     on a developer machine does not carry onto C on a Kiln box: the tool
     hash differs, and reattest refuses. There is no flag that relaxes this
     for rechecked notes. A P without a tree scope (an ordinary developer
     push) gets no rechecked note: C needs its gate run.

3. **How S runs.** Through the pre-push runner with `Settings.Commit = C`
   and `AttestOnly`, plus two new settings:
   - **only S**: every other step of the policy is skipped and not recorded;
   - **an explicit diff base, `recheck_base`**: the trusted base of C (ADR
     0010 §5): its first parent when C is on the anchor's first-parent line
     (a squash), its fork point when it came in through a merge's second
     parent. `credentials`, a delta scan and agent steps see C's own change,
     and `WARDEN_CHANGED_FILES` lists it. A push measures from the merge base
     with `<remote>/<branch>`, which for a squash already on `main` is C
     itself: an empty diff, on which those steps would pass on nothing. A
     commit with no base is refused.

   `rebase` behaves as in every attest-only run: it is skipped ("attest-only
   checks the commit as it is"). C is already on the branch, which is what
   `rebase` establishes. This is the treatment `provenance-main.yml` has
   always had.

   **The key during the re-run.** S runs repository commands while the
   process holds warden's signing key, which a gate run already does. As in
   a gate run, each step is a subprocess: its environment is the scrubbed
   one (no key bytes, no key path beyond what the user's own environment
   holds), it inherits no file descriptor warden opened (Go opens every
   file close-on-exec, the key file included), and its working directory
   is the disposable worktree, which holds no key. A test runs a step that
   dumps its environment and lists its descriptors, and asserts no key
   material appears. **Not closed here:** descriptors warden's own process
   inherited without close-on-exec (from git, a shell or a harness) still
   reach a step; that is a gap of every gate run, tracked as #486.
   **Accepted limit, unchanged from a gate run:** the key is a 0600 file in warden's configuration directory,
   and a step runs as the same user, so it can read that file from disk.
   The pinned-key trust model already assumes a signing machine runs only
   trusted code (ADR 0010 §6: never sign a run of untrusted code). Kiln
   signs with a key its boxes hold for that purpose.

4. **The note.** One record, signed by the re-attester's key, for C:
   - `commit_sha` C, `reattested_from` P, and `carried_original`, P's root
     record, unchanged (as today), including its tree scope;
   - `steps_run`, `evidence` and `evidence_chain_root` are the re-run's own:
     exactly the steps in S, with an evidence chain bound to C. `Attests(C)`
     holds for this record by itself;
   - inside `SigningPayload`: `rechecked` (S), `recheck_base`,
     `source_note` (the object id of P's note that was judged), and
     `recheck_scope`, the fingerprint and runner the recheck matched;
   - no `covers_from` (ADR 0011 §6).

5. **Verify.** A note with `rechecked` is a proof of C only if all of these
   hold, each failure reported by name:
   - its own signature verifies and its signer is trusted (pinned or on the
     roster). Carried trust does not apply: this record vouches for a run;
   - it attests C (`Attests(C)`);
   - `source_note` is read hash-verified by its id, holds the carried
     original exactly, and that record attests P under a trusted key with
     `tree(P) == tree(C)`;
   - the carried original's tree scope verifies, binds `tree(C)`, and its
     fingerprint equals `recheck_scope`. Under `--proof-key tree` (Kiln),
     the fingerprint verify computes for C on this machine with `--runner`
     must equal it too, as ADR 0010 §6 requires for any reuse;
   - `recheck_base` equals the trusted base verify recomputes for C;
   - R(C), recomputed from the configuration at C with the rules
     re-matched against `recheck_base..C`, is within T ∪ `rechecked`, and
     S\* (the commit-scoped steps of R(C), recomputed) is within
     `rechecked`. Neither set is taken from the note;
   - every step in `rechecked` is in `steps_run` and was observed passing,
     with `rebase` allowed to be the attest-only skip;
   - `not_rechecked` is empty.

   `verify --range`, `doctor`, `audit`, `evidence`, `fleet`, the MCP tools
   and `axi` read the same verdict.

6. **Older verifiers refuse it.** An older warden drops the new fields,
   recomputes a different payload, and fails the signature:

   | Older warden's path | Result |
   |---|---|
   | Pinned, own signature | payload differs → signature invalid → not trusted |
   | Carried trust | `steps_run` is S, not the original's → refused |
   | Unpinned | signed and invalid → refused |
   | `verify --range` | signed and invalid → `broken-chain` |

   A test strips the fields the way an older struct drops them and checks
   each path, as `TestReattest_PartialNoteIsRefusedByOlderVerifiers` does
   for ADR 0011. Upgrade verifiers before relying on rechecked notes.

7. **Not changed here.** `verify --proof-key tree` (ADR 0010) still refuses
   a gate with commit-scoped steps when no rechecked note exists. A caller
   gets reuse in that case by running `warden reattest C` on its own box
   with `--runner`, then verifying C.

## Consequences

- A squash merge in a repository with commit-scoped steps costs a run of
  only those steps, on a machine with a trusted key, instead of the whole
  gate. The steps that read history now read C's: a commit-message lint, a
  changelog check against tags, `credentials` over C's diff.
- Those steps can fail on C where they passed on P. Then no note is written
  and C needs its gate run and a fix, which is the right verdict (ADR 0011
  Consequences).
- The keyless `warden-reattest` action gains nothing for such repositories:
  it still writes no note, and Kiln or `provenance-main.yml` runs the gate.
- Rechecked notes need P to have been proven with a tree scope from the
  same environment. Squashes of pushes made on developer machines, without
  `--proof-key tree`, gain nothing: they need their gate run, as today.
  This is the intended trade (#478 review): a verdict is reused only from
  the environment that would reach it now.
- Re-matching rules against C's diff can require steps P never ran. Then
  reattest refuses and names them; the gate runs on C.
- The fingerprint gains the operator's global configuration, so the tree
  scope version changes. Scopes of the older version are refused for
  rechecked notes; `verify --proof-key tree` of a plain tree proof is
  unaffected.
