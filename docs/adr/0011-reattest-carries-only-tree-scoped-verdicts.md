# ADR 0011 — A re-attestation carries only tree-scoped verdicts

- Status: **Accepted**; amended by ADR 0013: reattest no longer writes the partial (`not_rechecked`) note, and a rechecked note re-matches the rules against the commit's own diff (§3)
- Date: 2026-12-15
- Issue: #436 (folds in #435), #439. Throughput milestone.

## Context

`warden reattest` relocates a trusted proof of commit P onto a commit C with
an identical tree, usually a squash merge. The note on C carries P's original
record (`carried_original`), and a verifier accepts it when that record
verifies under the roster and `tree(P) == tree(C)`. The re-attester needs no
trust and no key (#212 §7).

ADR 0010 §5 defines **commit-scoped** steps: steps whose verdict can depend on
the commit rather than the tree. Examples are `rebase`, `credentials`, a delta
`security-scan`, agent steps, a commit-message lint, and anything that reads
`WARDEN_BRANCH`/`WARDEN_CHANGED_FILES` or git history. Opaque steps not
declared `tree_safe:` also count. A squash commit has a new message, a new
diff against a possibly moved base, and a different history. A verdict
reached for P says nothing about these steps on C. Re-attestation carried them
anyway.

The owner's decision on #436: **re-verify, don't transfer; fail closed.** A
verdict holds for exactly what it checked.

## Decision

1. **Target, not in this change (#435).** `reattest` carries the tree-scoped
   results and re-runs the commit-scoped steps against C. It writes a note
   only if they pass. Doing that means running a subset of the gate in a
   worktree seeded at an arbitrary commit, and signing a record of the re-run
   that verify can combine with the carried original. That is its own change.

2. **This change: record and refuse.** When the source run had commit-scoped
   steps, `reattest` still relocates the proof, but:
   - the note names them in `not_rechecked`;
   - they are removed from the note's `steps_run`, which then lists exactly
     the verdicts the note carries;
   - the CLI says the note is NOT a proof and gives the fix. Single-commit
     `reattest` exits 1; `reattest --all` exits 0 and lists these commits
     separately (the `warden-reattest` action counts only `warden:
     re-attested` lines);
   - a machine without a signing key writes nothing (§3).

   `verify`, `verify --range`, `doctor`, `audit`, `evidence`, `fleet`, the
   MCP tools and `axi` treat such a commit as **not proven**. The refusal names
   the steps and the fix: run the gate on that commit. Kiln and
   `provenance-main.yml` already do that whenever verify refuses. The gate's
   note is written with `notes add -f` and replaces the re-attestation. Audit
   tallies count these commits in a `not_rechecked` bucket: gated content,
   neither verified nor a bypass.

3. **Verify recomputes; the note's list is advisory.** A re-attestation needs
   no trust from its writer. A rule that only refused notes which *say*
   `not_rechecked` could therefore be bypassed by any note that omits the
   field, including every note an older warden writes. So verify recomputes
   the carried run's commit-scoped steps from:
   - what the run **signed**: `steps_run` and `agent`, the outcome of rule
     matching, so no rule is re-matched;
   - the configuration **committed at C**, whose tree is P's tree:
     commands, security-scan mode, `commit_scoped:` and `tree_safe:`;
   - the configurations of the **trusted bases** of C and of the carried
     original's commit P (ADR 0010 §5, #440): a step is tree-safe only if
     every base declares it too, for the same command, and every base's
     `commit_scoped:` entries count as well. Otherwise a pull request could
     declare its own history-reading step `tree_safe:` and have the verdict
     carried onto its squash commit, or, after a rebase-merge, onto the later
     commits of its own series (C2's parent C1 carries the declaration; P2's
     fork point does not). A squash commit is already on the base branch's
     first-parent line, so its base is its first parent, the branch before
     the merge; a commit merged in through a second parent has its fork point
     as base. `verify --range` measures the bases from the gate's own BASE;
     everything else from the remote's default branch, never from the branch
     under test.

   It then adds the note's own list. If the configuration cannot be read, at
   C or at the trusted base, every recorded step counts as not re-checked. This applies to **every**
   re-attestation, including notes written before this change, by the
   owner's decision (fail closed, legacy included).

4. **Older verifiers refuse what newer ones refuse.** `not_rechecked` sits
   *inside* `SigningPayload`. An older warden reading a partial note:

   | Older warden's path | Result |
   |---|---|
   | Pinned, own signature | drops `not_rechecked`, recomputes a different payload → signature invalid → not trusted |
   | Pinned, carried trust | its comparison allows only commit/source/key/algorithm to differ; `steps_run` differs → refused |
   | Unpinned | signed and invalid → refused |
   | `verify --range` | signed and invalid → `broken-chain` |

   The note is refused on every path. An older warden reports it as a broken
   signature rather than naming the reason. That is fail-closed, and accepted.
   An unsigned partial note would pass an older unpinned verify on `Attests`
   alone. That is why a keyless machine writes nothing.
   `TestReattest_PartialNoteIsRefusedByOlderVerifiers` strips the field the
   way an older struct drops it and checks each path. It is mutation-checked:
   keeping the full `steps_run` turns it red.

   An older warden still writes re-attestations without the field and still
   accepts them itself. A newer verifier refuses them (§3). Upgrade the
   verifiers (Kiln boxes, CI) before relying on this.

5. **No commit-scoped change for tree-only gates.** If the source gate has no
   commit-scoped step, the note has no `not_rechecked` key and the same
   `steps_run`, and verify accepts it as before. Its one change is §6.

6. **A re-attestation has no push span (#439).** A gated push signs
   `covers_from`: everything in `(covers_from, tip]` went out in that push.
   Older wardens copied the source's `covers_from` onto the relocated note.
   Read on the target branch, `(covers_from, C]` is not what the PR pushed:
   on main it holds every commit landed since the PR branched. A
   `--no-verify` push among them then counted as covered, in `verify
   --range` and in doctor/audit/evidence/fleet alike.
   - `reattest` drops `covers_from`. The span stays, signed, in the carried
     original. The carried-trust comparison accepts an absent span, and
     only an absent one: any other value must still equal the original's.
   - Both span readers (`verify --range` coverage and doctor's
     `markCovered`) read `RunRecord.SpanBase()`, which is empty for any note
     with `reattested_from`. Notes an older warden wrote, span and all, cover
     nothing either.
   - Older verifiers and the dropped span:

     | Older warden's path | Result |
     |---|---|
     | Pinned, own signature (re-attester's key on the roster) | signature covers the payload as written → accepted, as before |
     | Carried trust (keyless or unlisted re-attester) | `covers_from` differs from the original → refused |
     | `verify --range`, doctor | no span on the note → covers nothing |

     So an older verifier accepts no more than before, and refuses keyless
     re-attestations of tree-only gates too. Those were what the
     `warden-reattest` action writes on a CI runner. Kiln then re-runs the
     gate on such a commit. Upgrade the verifiers first. An older verifier
     still reads the copied span of notes written before this change; only an
     upgrade fixes that.

7. **A span proves no more than its tip.** When the note at a push tip is
   not proven for want of commit-scoped steps, the commits its span
   published are not proven either. `verify --range` already said so
   (`not-rechecked`, `covered_by` the tip). Doctor now carries the tip's
   `not_rechecked` steps onto each covered commit. Audit, evidence and fleet
   count them as not re-checked, not covered, so they agree with
   `verify --range`. Since §6, only a gate note that names `not_rechecked`
   itself can reach this. Warden never writes one, so §7 is defence in depth.

## Consequences

- **Existing re-attestations stop verifying in repos whose gate has
  commit-scoped steps.** That is most repos, because opaque steps count until
  declared `tree_safe:`. Measured on 2026-12-15 from the local notes refs:
  warden 102, kraftsport-coach 136, devatlas 33, netrun 11, rollops 5,
  nexa 2, armada 1. These counts are approximate: they come from local notes
  refs that were not fetched first. The cost is a gate run per affected commit when it is
  next built or checked; nothing unverified passes.
- Kiln's re-prove is the real gate on the squash commit. Commit-scoped steps
  can fail there: kraftsport-coach's `changelog-current` reads the shipped
  tags, and its `release-notes` is a script that counts as commit-scoped
  until declared `tree_safe:`. A squash commit's history, tags, diff and
  message differ from the PR head's. That is the correct verdict, but it is a
  delivery risk, not only time: such a commit is not deliverable until fixed
  on a later commit.
- `kiln verify <image> --dir` reports the source gate as failed for an
  artifact built on such a note. Re-run the gate on the source commit to fix
  that. RollOps admission is unaffected: it checks the signed verification
  summary carried on the artifact, not the note.
- The classification uses the configuration committed at C. A gate that ran
  with an uncommitted configuration is classified by the committed one. This
  is the same limit as ADR 0010's policy recomputation.
- Doctor's recomputation reads the configuration once per re-attested commit.
  It is not cached. On a trunk with hundreds of squash merges this costs
  hundreds of `git show` calls.
- §1 (#435) remains open. It will let a re-attestation become a proof again
  by re-running only the commit-scoped steps.
