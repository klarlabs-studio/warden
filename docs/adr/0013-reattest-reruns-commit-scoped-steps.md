# ADR 0013 — A re-attestation re-runs the commit-scoped steps

- Status: **Proposed**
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

1. **When.** `warden reattest` (single and `--all`) computes S, the
   commit-scoped steps of the carried run, exactly as verify does (ADR 0011
   §3: what the run signed, the configuration committed at C, and the
   declarations of the trusted bases of C and of the source). If S is empty,
   nothing changes. If S is not empty:
   - with warden's in-process key, and that key on the trust roster, it
     re-runs S against C (§2). It writes a note only if every step in S
     passes (§3). If a step fails or cannot run, it refuses and writes
     nothing, and says which step and why;
   - without such a key it writes nothing, as today (ADR 0011 §2), and says
     the gate has to run on C.

   ADR 0011's partial note (`not_rechecked`) is no longer written. Verify
   keeps refusing the ones that exist.

2. **How S runs.** Through the pre-push runner with `Settings.Commit = C`
   and `AttestOnly`, plus two new settings:
   - **only S**: every other step of the policy is skipped and not recorded;
   - **an explicit diff base**: the trusted base of C (ADR 0010 §5): its
     first parent when C is on the anchor's first-parent line (a squash),
     its fork point when it came in through a merge's second parent. So
     `credentials`, a delta scan and agent steps see C's own change, and
     `WARDEN_CHANGED_FILES` lists it. A commit with no base (no anchor, a
     root commit, unrelated history) is refused: there is no change to
     measure.

   `rebase` behaves as in every attest-only run: it is skipped ("attest-only
   checks the commit as it is"). C is already on the branch, which is what
   `rebase` exists to establish. This is the same treatment the post-merge
   CI gate (`provenance-main.yml`) has always had.

3. **The note.** One record, signed by the re-attester's key, for C:
   - `commit_sha` C, `reattested_from` P, and `carried_original`, P's root
     record, unchanged (as today);
   - `steps_run`, `evidence` and `evidence_chain_root` are the re-run's own:
     exactly the steps in S, with an evidence chain bound to C. `Attests(C)`
     holds for this record by itself;
   - `rechecked`: S, the steps this record re-ran;
   - `recheck_base`: the commit the re-run measured its diff from.

   `rechecked` and `recheck_base` sit **inside** `SigningPayload`, so an
   older warden fails closed (§5). `covers_from` stays absent (ADR 0011 §6).

4. **Verify.** A note with `rechecked` is a proof of C only if all of these
   hold, each failure reported by name:
   - its own signature verifies and its signer is trusted (pinned or on the
     roster). Carried trust does not apply: this record vouches for a run;
   - it attests C (`Attests(C)`: evidence present, chain intact, bound to C);
   - the carried original attests P under a trusted key and
     `tree(P) == tree(C)`, as today;
   - S\*, the commit-scoped steps verify **recomputes** (ADR 0011 §3), is a
     subset of `rechecked`. The note's list is not taken at its word;
   - every step in `rechecked` is in `steps_run` and was observed passing,
     with `rebase` allowed to be the attest-only skip;
   - `recheck_base` equals the trusted base verify recomputes for C. A note
     whose re-run measured from anywhere else (C itself, giving an empty
     diff) is refused;
   - `not_rechecked` is empty.

   The verdicts the note carries are P's for the steps outside S\*, and its
   own for S. `verify --range`, `doctor`, `audit`, `evidence`, `fleet`, the
   MCP tools and `axi` read the same verdict.

5. **Older verifiers refuse it.** An older warden drops `rechecked` and
   `recheck_base`, recomputes a different payload, and fails the signature:

   | Older warden's path | Result |
   |---|---|
   | Pinned, own signature | payload differs → signature invalid → not trusted |
   | Carried trust | `steps_run` is S, not the original's → refused |
   | Unpinned | signed and invalid → refused |
   | `verify --range` | signed and invalid → `broken-chain` |

   A test strips the two fields the way an older struct drops them and
   checks each path, as `TestReattest_PartialNoteIsRefusedByOlderVerifiers`
   does for ADR 0011. Upgrade verifiers before relying on rechecked notes;
   until then they cost a gate run, as today.

6. **Not changed here.** `verify --proof-key tree` (ADR 0010) still refuses
   a gate with commit-scoped steps. A caller that wants reuse in that case
   runs `warden reattest C` on its own box: that writes a commit-bound note
   for C, which a plain `verify` accepts. Whether that path should also
   require the carried original's tree-scope fingerprint to match the
   re-attesting machine (ADR 0010 §4) is an open question for the owner
   (see Consequences).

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
- **Open question.** A re-attestation carries P's tree-scoped verdicts
  whatever toolchain produced them; reattest never checked the environment.
  ADR 0010's fingerprint exists for exactly that question. Recommendation:
  keep reattest's semantics for the squash-repair path, and when the caller
  passes `--proof-key tree --runner <id>`, also require the carried
  original's tree scope to match this machine's fingerprint, so Kiln's reuse
  keeps ADR 0010's guarantee. Not built until decided.
