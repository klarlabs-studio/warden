# The format of a warden note

When a gate passes, warden writes a record of it as a Git note. This page
describes that record, so that you can read and check it without warden.
`scripts/note_format_test.go` compares the field tables with the code, and
`scripts/verify_note_test.go` runs the check against notes that warden's own
code signed.

## Where it is

The note is on the commit it is for, under `refs/notes/warden`. A clone does not
fetch it by itself:

```sh
git fetch origin refs/notes/warden:refs/notes/warden
git notes --ref=warden show <commit>
```

If you have written notes in this clone that are not pushed yet, fetch into
another ref, or Git refuses the update.

It is one JSON object on one line. A field without a value is mostly left out;
an absent field means "not recorded", never "no" or "none".

A note that is an object with a `payloadType` counts as one in a newer format
([format 2](note-format-v2.md), which no released warden writes yet):
warden does not judge it and never replaces it. If it is not a real note,
remove it with `git notes --ref=warden remove <commit>`, publish that with
`git push --no-verify origin refs/notes/warden`, and run the gate again. Upgrade
warden first and look once more: a removed note may have been the only proof.

## Check it without warden

You need `git`, `jq` 1.7 or later and `openssl` (OpenSSL 1.1.1 or later). An older
`jq` rounds numbers of more than 15 digits; the script exits with 2 when a note
has one, and works otherwise. For a
note signed with an SSH key you also need `ssh-keygen`. The `openssl` that macOS
ships is LibreSSL and may not read ed25519 keys; the script says so and exits
with 2.

```sh
scripts/verify-note.sh <commit> <fingerprint>
```

[`scripts/verify-note.sh`](../scripts/verify-note.sh) is short and meant to be
read. It checks that:

1. `commit_sha` is this commit.
2. There is evidence, `evidence_chain_root` is the first entry's `hash`, and
   each `previous_hash` is the `hash` before it.
3. The signature holds. The signed bytes are the note without the top-level
   fields `signature`, `timings`, `tree_scope` and `carried_original`; every
   other field, `public_key` included, stays in its order. They are compact
   JSON as Go writes it: `<`, `>`, `&`, U+2028 and U+2029 inside strings are
   written as `\u003c`, `\u003e`, `\u0026`, `\u2028` and `\u2029`. An SSH
   signature uses the namespace `warden-provenance`.
4. The signer's fingerprint is the one you gave. For warden's own key it is the
   first 16 hex digits of the SHA-256 of the 32 key bytes; for an SSH key it is
   what `ssh-keygen -lf` prints.
5. The note has no field that weakens its claim or that the script does not know.

`public_key`, `signature`, `commit_sha` and `algorithm` must have exactly the
form described here. A key or signature with a second line, a tab or anything
else around it is refused before another tool reads it.

After `verified:` the script prints what the note says of each step, names the
steps that were skipped, advisory or have no result, and names the blocks
(`timings`, `tree_scope`) that this check does not cover. A verified record is
not the same as "every step passed". Control characters in names from the note
are printed escaped, as `%1B` for ESC.

| exit | meaning |
|---|---|
| 0 | verified |
| 1 | refused: no note, or a check failed |
| 2 | wrong use, or a tool is missing or too old |
| 3 | not judged: use `warden verify` |

**Take the fingerprint from somewhere other than the note.** A note always
agrees with the key inside it. A repository lists its signers under
`trusted_keys` in `.warden.yaml`; read them from a commit you already trust, not
from the change you are checking.

### What a verified note does not tell you

- It says that the holder of the key vouches for the record. It does not prove
  that the machine was honest.
- The evidence hashes show that entries were not removed or reordered. They
  cannot be recomputed from the note.
- The script does not apply `retired_keys`
  ([rotation](key-rotation.md)), required steps or profiles. `warden verify` and
  `warden doctor` do.

## The version rule

The note has no version number of its own. `warden_version` says who wrote it
and decides nothing. Instead:

- A field keeps its name, its meaning and its place in the order. It is never
  reused for something else.
- A new field is left out when it has no value, so notes that do not use it stay
  the same byte for byte.
- A new field that changes what the note claims goes inside the signed bytes. An
  older warden does not know it, computes other bytes and refuses the signature.
  It fails safe instead of missing the change.
- A new field that changes nothing about the claim goes outside the signed bytes
  with a signature of its own, so older versions still accept the note.
- A new signature method gets a new `algorithm` value, which older versions
  refuse.
- `profile`, `scope`, `contracts` and `tree_scope` carry a `version` of their
  own.

If you write your own reader, treat a field you do not know as "I cannot judge
this note", not as something to skip.

## Fields

`[]` is an entry of a list and `<key>` an entry of a map, usually a step name.

### Identity

Always present, except where a row says otherwise.

| field | meaning |
|---|---|
| `run_id` | identifier of the run |
| `timestamp` | when the record was made, by the clock of the signing machine |
| `warden_version` | version that wrote the note |
| `commit_sha` | full id of the one commit the note is for. Missing on notes from before 0.10.0, which prove nothing about any commit |
| `covers_from` | the commit the push started from. The signer vouches for the span after it up to `commit_sha`; only the tree of `commit_sha` was checked. Ignored on a re-attestation |

### What ran

A step in `steps_run` was planned and did not stop the gate. It may have been skipped, advisory or taken from a cache: the evidence `kind` and `step_outcomes` say what is known.

| field | meaning |
|---|---|
| `agent` | step name → coding agent the policy assigned to it |
| `steps_run` | names of the steps, in order |
| `matched_rules` | the policy rules that applied |
| `evidence_chain_root` | `hash` of the first evidence entry |
| `evidence` | one entry per result, in order |
| `evidence[].kind` | what the entry is about, such as `lint.pass` or `review.advisory`; `external.` in front means reported, not observed |
| `evidence[].source` | who recorded it |
| `evidence[].hash` | link hash. It cannot be recomputed from the note, which does not carry the step's output |
| `evidence[].previous_hash` | `hash` of the entry before; absent on the first |
| `evidence[].timestamp` | time of the entry, when recorded |
| `deadlines_ms` | step name → time limit in milliseconds that warden enforced; only under a profile that requires limits |

### Scheduled and release runs

Present only in the record of `warden run schedule` or `warden run release`, in
`refs/notes/warden-lane/<os>-<arch>`, named after the machine that ran it
([ADR 0025](adr/0025-check-lanes.md)). The note is
`{"schema": "warden.lane-results/v1", "runs": {"<lane>": [record, …]}}`: by
lane, newest first, every run of that machine that still holds the newest
result of a step on a platform. Such a record never counts as a push's: its
`commit_sha` is empty.

| field | meaning |
|---|---|
| `lane` | the list that ran, `schedule` or `release` |
| `lane_commit_sha` | the commit the run was about |
| `lane_verdict` | how it ended: `passed`, `failed` or `blocked` |

### Containers

Present only for steps that ran in a container.

| field | meaning |
|---|---|
| `step_platforms` | step name → the `os/arch` a step with a declared platform ran on; in a scheduled or release run, every step's ([ADR 0025](adr/0025-check-lanes.md)) |
| `environments` | step name → the environment observed |
| `environments.<key>.runtime` | container engine |
| `environments.<key>.image` | image as the configuration names it |
| `environments.<key>.image_id` | digest of the image that ran |
| `environments.<key>.platform` | platform of the image, such as `linux/arm64` |
| `environments.<key>.network` | network mode |
| `environments.<key>.host_os` | operating system of the machine |
| `environments.<key>.guest_os` | operating system inside the container |
| `environments.<key>.image_id_kind` | what `image_id` is the digest of, such as `manifest` |
| `environments.<key>.image_index_digest` | digest of the image index, where the engine reports one |
| `observations` | step name → limits the step itself saw before its command started. An absent value was not observed; `-1` means unlimited |
| `observations.<key>.cgroup` | `v2` when that hierarchy was read |
| `observations.<key>.memory_bytes` | memory limit |
| `observations.<key>.swap_bytes` | swap limit |
| `observations.<key>.pids` | process limit |
| `observations.<key>.cpu_quota` | CPU quota |
| `observations.<key>.cpu_period` | CPU period the quota refers to |
| `observations.<key>.routes` | number of IPv4 routes |
| `observations.<key>.routes_ipv6` | number of IPv6 routes outside loopback |
| `contracts` | step name → digests of what one fresh execution ran with |
| `contracts.<key>.version` | version of this block |
| `contracts.<key>.command_digest` | digest of the command |
| `contracts.<key>.configuration_digest` | digest of the configuration |
| `contracts.<key>.context_digest` | digest of the context variables the step got |
| `contracts.<key>.tree_sha` | tree it ran on |
| `contracts.<key>.inputs` | path → digest of the tracked manifests |
| `contracts.<key>.environment` | as `environments.<key>` |
| `contracts.<key>.environment.runtime` | container engine |
| `contracts.<key>.environment.image` | image as the configuration names it |
| `contracts.<key>.environment.image_id` | digest of the image that ran |
| `contracts.<key>.environment.platform` | platform of the image, such as `linux/arm64` |
| `contracts.<key>.environment.network` | network mode |
| `contracts.<key>.environment.host_os` | operating system of the machine |
| `contracts.<key>.environment.guest_os` | operating system inside the container |
| `contracts.<key>.environment.image_id_kind` | what `image_id` is the digest of, such as `manifest` |
| `contracts.<key>.environment.image_index_digest` | digest of the image index, where the engine reports one |

### Dependencies

What the commit carries, not what was installed.

| field | meaning |
|---|---|
| `dependencies` | lockfiles in the commit |
| `dependencies[].ecosystem` | such as `go.mod` |
| `dependencies[].path` | path in the repository |
| `dependencies[].digest` | SHA-256 of the contents |
| `dependencies_drifted` | lockfiles that did not match the installed packages. Absent means nothing was detected, not that all matched |
| `dependencies_drifted[].lockfile` | path of the lockfile |
| `dependencies_drifted[].missing` | packages not installed |
| `dependencies_drifted[].mismatched` | packages installed in another version |

### Agent trace

| field | meaning |
|---|---|
| `agent_trace` | a trace file an agent wrote about its own work, fixed by digest |
| `agent_trace.digest` | SHA-256 of the file |
| `agent_trace.path` | where it was read |
| `agent_trace.spec_version` | version the file declares |
| `agent_trace.trace_id` | id the file declares |

### Compliance profile

Present only when a [compliance profile](agent-profiles.md) was in force.

| field | meaning |
|---|---|
| `profile` | the profile |
| `profile.name` | its name |
| `profile.version` | its version |
| `profile.digest` | digest of its definition as the writer knew it |
| `step_outcomes` | step name → what warden observed of it |
| `step_outcomes.<key>.outcome` | `executed`, `cached`, `predicted`, `skipped` or `advisory`. Not a verdict |
| `step_outcomes.<key>.agent` | agent that ran it |
| `step_outcomes.<key>.isolated` | `true` when the agent ran in its own clone |
| `step_outcomes.<key>.tree_unchanged` | whether the agent left the checked files as they were |
| `step_outcomes.<key>.env_allowlisted` | `true` when the agent saw only the allowed variables |
| `approval` | how the approval gate was answered |
| `approval.required` | whether an answer was needed |
| `approval.channel` | `none`, `auto`, `tty` or `tui`. A terminal answered, which does not prove that a person did |
| `approval.principal` | name the approving program gave itself, not a checked identity |
| `authorship` | declarations by agents that warden saw. Its absence does not say that a person wrote the change |
| `authorship.trailers` | matching commit trailers |
| `authorship.trailers[].commit` | commit that carries it |
| `authorship.trailers[].agent` | agent it names |
| `authorship.trailers[].trailer` | the trailer, as `Key: value` |
| `authorship.env_markers` | matching variables in the environment of the gate |
| `authorship.env_markers[].name` | name of the variable |
| `authorship.env_markers[].agent` | agent that sets it |

### Weaker and moved claims

A note with any of these says less than, or something other than, "warden ran these steps on this commit". The recipe below does not judge them.

| field | meaning |
|---|---|
| `external_run` | the checks ran elsewhere; the signer only vouches for the report |
| `external_run.provider` | platform, such as `github-actions` |
| `external_run.run_id` | the run |
| `external_run.attempt` | its attempt |
| `external_run.url` | link to it |
| `external_run.repository` | repository it ran in |
| `external_run.commit` | commit it ran on; must equal `commit_sha` |
| `external_run.checks` | the checks it reported as passed |
| `reattested_from` | the commit that was really checked. Its tree must equal this commit's |
| `carried_original` | the whole note of that commit, with its own signature. **Not covered by this note's signature** |
| `not_rechecked` | steps that depend on the commit and did not run again. Such a note is no proof |
| `rechecked` | steps that did run again on this commit |
| `recheck_base` | commit their diff was measured from |
| `source_note` | object id of the note that was carried over |
| `recheck_scope` | fingerprint of the machine that ran them again |
| `recheck_scope.warden_version` | version that ran the gate |
| `recheck_scope.policy_digest` | digest of the resolved policy |
| `recheck_scope.tools` | programs the steps' commands start, sorted by name |
| `recheck_scope.tools[].name` | name the command used |
| `recheck_scope.tools[].path` | path it resolved to; absent when it did not |
| `recheck_scope.tools[].digest` | SHA-256 of that file; absent when it did not resolve |
| `recheck_scope.platform` | operating system and architecture of the warden that ran |
| `recheck_scope.runner` | name the caller gave this runner |
| `recheck_scope.operator_config` | digest of the user's own warden configuration |
| `scope` | which workspaces of a monorepo were checked. Anything but `full` is a partial check |
| `scope.version` | version of the selection rules |
| `scope.kind` | `full` or `affected` |
| `scope.anchor` | commit of the full run an `affected` one builds on |
| `scope.anchor_tree` | its tree |
| `scope.head_tree` | tree the checks ran on |
| `scope.configuration_digest` | digest of the configuration |
| `scope.graph_digest` | digest of the workspace graph |
| `scope.selection_digest` | digest of the selection and its inputs |
| `scope.workspaces` | every workspace found |
| `scope.full` | why everything was selected, when a rule forced it |
| `scope.full.rule` | the rule |
| `scope.full.path` | first changed path it matched |
| `scope.full.pattern` | pattern that matched |
| `scope.selected` | the workspaces selected |
| `scope.selected[].id` | path of the workspace |
| `scope.selected[].name` | its name |
| `scope.selected[].reasons` | why it was selected |
| `scope.selected[].reasons[].kind` | `changed`, `dependent` or `full` |
| `scope.selected[].reasons[].paths` | changed paths in it |
| `scope.selected[].reasons[].via` | workspaces it depends on that were affected |
| `scope.removed` | affected workspaces the change deleted |
| `scope.steps` | step name → what it ran for |
| `scope.steps.<key>.selected` | workspaces it ran for |
| `scope.steps.<key>.template_digest` | digest of its command template |
| `scope.sparse` | present when only part of the tree was checked out |
| `scope.sparse.cone` | the directories checked out |

### Signature

| field | meaning |
|---|---|
| `public_key` | the signer's public key: 32 bytes in base64, or an `ssh-…` line when `algorithm` is `ssh` |
| `signature` | base64 signature. Missing on an unsigned note |
| `algorithm` | absent for ed25519 with warden's own key, `ssh` for an OpenSSH signature. A reader refuses any other value |

### Outside the signature

These blocks are left out of the signed bytes and carry a signature of their own by the same key. The recipe does not check them, and nothing about the verdict depends on them.

| field | meaning |
|---|---|
| `timings` | how long the run took |
| `timings.started_at` | start of the first batch |
| `timings.finished_at` | end of the last batch |
| `timings.duration_ms` | duration in milliseconds, without a wait for the gate queue between two batches |
| `timings.batches` | groups of steps that ran together |
| `timings.batches[].index` | number of the batch, from 1 |
| `timings.batches[].steps` | its steps |
| `timings.batches[].parallel` | whether they ran at the same time |
| `timings.batches[].started_at` | start |
| `timings.batches[].finished_at` | end |
| `timings.batches[].duration_ms` | duration in milliseconds |
| `timings.steps` | every planned step |
| `timings.steps[].step` | its name |
| `timings.steps[].batch` | its batch |
| `timings.steps[].status` | `pass`, `fail`, `needs_approval`, `advisory`, `timed_out`, `error` or `not_run` |
| `timings.steps[].outcome` | as `step_outcomes.<key>.outcome` |
| `timings.steps[].started_at` | start |
| `timings.steps[].finished_at` | end |
| `timings.steps[].duration_ms` | duration in milliseconds; absent when it did not run |
| `timings.signature` | signature over `warden-timings-v1`, a newline, and the block bound to its run |
| `tree_scope` | claim that the result also holds for another commit with the same tree |
| `tree_scope.version` | version of this block |
| `tree_scope.tree` | the tree |
| `tree_scope.fingerprint` | what else the result depends on |
| `tree_scope.fingerprint.warden_version` | version that ran the gate |
| `tree_scope.fingerprint.policy_digest` | digest of the resolved policy |
| `tree_scope.fingerprint.tools` | programs the steps' commands start, sorted by name |
| `tree_scope.fingerprint.tools[].name` | name the command used |
| `tree_scope.fingerprint.tools[].path` | path it resolved to; absent when it did not |
| `tree_scope.fingerprint.tools[].digest` | SHA-256 of that file; absent when it did not resolve |
| `tree_scope.fingerprint.platform` | operating system and architecture of the warden that ran |
| `tree_scope.fingerprint.runner` | name the caller gave this runner |
| `tree_scope.fingerprint.operator_config` | digest of the user's own warden configuration |
| `tree_scope.commit_scoped` | steps that depend on the commit; with any, the block cannot be reused |
| `tree_scope.signature` | signature over the block and the digest of the signed bytes |
