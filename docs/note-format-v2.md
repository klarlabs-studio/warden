# The format of a warden note, version 2

> **Draft until warden 0.56.0 is released.** Until then the rules and the test
> vectors can still change; take a copy from the release. warden 0.56.0 reads
> this format, and no released warden writes it. [Format 1](note-format.md) is
> what warden writes today.

Any tool that gates a commit can write such a note, and any tool can check one.
It takes three standards and no warden: Git, a
[DSSE](https://github.com/secure-systems-lab/dsse) envelope, and an
[in-toto statement](https://github.com/in-toto/attestation). The reasons are in
[ADR 0023](adr/0023-the-note-is-a-signed-statement.md).

- **Definition:** [`provenance-v2.schema.json`](../internal/domain/schema/provenance-v2.schema.json),
  JSON Schema 2020-12. It describes the payload of the envelope.
- **Test vectors:** [`testdata/statement-v2`](../testdata/statement-v2).

## Where it is

On the commit it is for. warden uses `refs/notes/warden`, as for format 1; another
tool may use another notes ref. There is one note per commit and ref. In warden's
ref, a note with a `payloadType` is an envelope, and any other is format 1.

## How to check a note

Do these in order, and refuse at the first that fails. The word in brackets is the
reason the test vectors use.

1. The note is at most 1 MiB (1,048,576 bytes), and is one JSON object with
   exactly `payloadType`, `payload` and `signatures`. Objects and lists nest at
   most 64 levels deep, the outermost included. No key appears twice, also not
   written with an escape, and nothing follows the object. Each signature has
   `sig`, and may have `keyid`, and nothing else. `payload` and `sig` are base64
   in the standard alphabet with padding and without line breaks: some decoders
   skip those. (`envelope`)
2. `payloadType` is `application/vnd.in-toto+json`. (`payload-type`)
3. There is a signature (`unsigned`), and one of them is by a key you pinned
   (`signer`). It covers DSSE's encoding of the type and the payload bytes.
   `keyid` is only a hint: match the key itself. A retired key counts only on the
   last commit it may vouch for and that commit's ancestors, which Git tells you;
   the run's time does not. (`retired-signer`) If you pinned a fingerprint and
   not the key, take `predicate.signer.publicKey` from the payload and nothing
   else, with the limits of steps 1 and 4. Compare its fingerprint with yours,
   and then check the signature with that key. Pin the whole key where you can.
4. The payload is one JSON object, with the same limit of 64 levels, no key twice
   and nothing after it. `predicateType` is `https://warden.klarlabs.de/provenance/v2`
   (`predicate-type`), and the object matches the schema. No two steps have the
   same name, which a schema cannot say. (`schema`) `signer.algorithm` is one you
   support: refuse `ssh` unless you check SSH signatures. `signer.publicKey` is
   the pinned key whose signature holds, not another one. (`signer`)
5. The subject is the full id of the commit you ask about (`commit`), and `tree`
   is that commit's tree. (`tree`)
6. `kind` is `gate` (`kind`), `scope.kind` is `full` (`scope`), and no step is
   `notRechecked`. (`not-rechecked`) `reattested` needs the
   [rules below](#re-attested-notes); without them, refuse it.
7. What you require yourself holds:
   - Each step you require has the result `pass` and was not `skipped`. An
     `advisory` step may have failed, so it satisfies nothing. (`required-step`)
   - **`predicted` and `cached` mean that the step did not run in this run.** An
     earlier pass on the same input stands for it. If you want execution, accept
     only `executed`. (`required-step`)
   - The policy digest (`policy`) and `repository` (`repository`) are the ones you
     pinned, compared character for character.
   - `reference.commit` is the target branch's current tip, and each of its
     `requiredSteps` has a pass by the first rule above. (`reference`)
8. `finishedAt` is not before `startedAt` (`schema`), not more than five minutes
   in the future (`future`), and not older than you allow. (`too-old`)

**Never read anything else in the payload before step 3 holds, and never skip a field you do not
know.** A reader may refuse more than this. It must not accept what this refuses.

## Fields of the predicate

| Field | Meaning |
|---|---|
| `kind` | `gate`: the tool that signed ran the steps on this commit. `external`: another system reported them. `reattested`: they ran on another commit with the same tree |
| `tree` | tree of the subject's commit |
| `scope` | `full`, or `affected` with the `workspaces` that were checked |
| `steps[]` | the steps, in order; in a re-attested note only those that ran again. Each name appears once. `result` is the verdict: `pass`, or `advisory` for a step that may have failed. `outcome` is what the tool saw: `executed`, `cached` (an earlier pass was reused), `predicted` (a pass on the same staged content stands for it) or `skipped`. `commitScoped` says that the result can depend on more than the tree |
| `policy` | digest of the resolved policy, the branch it was resolved for, and the compliance profile. The same digest means the same policy. Another digest says only that something differs: it also covers the rules this change matched |
| `reference` | the steps that the policy of a target branch, at one commit of it, needs to have run for this change. Whether they did is yours to read from `steps` |
| `runner` | the machine. `platform`; `tool`, the name and version of the tool that ran the steps and signed; `programs`, what the steps' commands start, with digests, where one without a digest was not found; `name`, a name for the runner; `operatorConfig`, a digest of settings outside the tree that can change what a step sees, such as Git's line endings. What a script starts by itself is not seen. There are no paths and no values of variables |
| `repository` | URL of the remote, without credentials. The signer's word; a mirror has another one |
| `pushBase`, `diffBase` | where the push started, and what the change was measured from. Only the tip's tree was checked, not each commit in between |
| `runId`, `startedAt`, `finishedAt` | the run, by the clock of the signing machine |
| `signer` | the key the note was signed with. It decides nothing: your pins do |
| `external`, `reattested` | present exactly for that `kind` |
| `details` | more of the producer's record, for people and for its own reports. Nothing in it may change a verdict, so its content can grow without a new version |

**Reusing a result for another commit is not part of this format.** A note speaks
for its own commit. A reader that lends its result to another commit with the
same tree takes that on itself, and needs its own rules on `commitScoped` steps
and on which parts of `runner` must be equal. warden's own reuse wants all of
them equal, `operatorConfig` included.

**The tree is not in the subject on purpose.** in-toto lets two sets of digests
match when any one of them does. A tree there would make the note fit every
commit with that tree.

## Versions

The version is the number in `predicateType`. Except inside `details`, a field,
a value or a meaning is never added, changed or removed without a new number.
Refuse a number you do not know.

## Re-attested notes

A squash merge makes a new commit with the tree of one that has passed its gate.
A note of the kind `reattested` carries that proof over. Its signature covers
`diffBase` and the steps that ran again on the new commit, and the original note
is inside it. warden accepts it only if all of this holds:

1. `reattested.original` is the original note, complete. It is checked by itself
   as above, by the same pinned keys, for the commit `reattested.from`.
   That includes the tree git has for `reattested.from`. After a squash merge a
   fresh clone does not have that commit. **Refuse the note until it is there**:
   without it, the tree is only what the note says. warden keeps the commit at
   the remote as `refs/warden/attested/<commit>`, so it can be fetched. Format 1
   has the same rule.
2. The original is of the kind `gate`. An original that is itself re-attested is
   refused: there is one level only.
3. `tree`, `policy.digest` and the whole of `runner` are the same in both, and
   both have `runner.operatorConfig`.
4. `steps` are only those that ran again. Every step whose result can depend on
   the commit has to be there. That is worked out from the policy at the commit,
   not from `commitScoped`.
5. A step in both counts as it ended when it ran again, also if that is worse. A
   step only in the original counts as it ended there. A step in neither is
   missing.
6. `diffBase` is the commit that the new commit's change is measured from, and
   the verifier works it out too.
7. The new note is signed by a pinned key. Only if `steps` is empty does its
   signer not matter: it then says nothing of its own and only points to the
   original. Its signature must hold all the same.

The vectors do not cover these rules, because they need a repository. A reader
other than warden can refuse the kind.

## Test vectors

Each file in `testdata/statement-v2` is one case:

| Key | Content |
|---|---|
| `description` | what the case is |
| `question` | what the reader asks and knows by itself: `commit`, `tree`, `keys`, `keyFingerprints` (the first 8 bytes of the SHA-256 of the raw public key, in hex), `retiredKeys` (`covers`: whether Git says the key may vouch for the commit), `now`, `maxAgeSeconds`, `requiredSteps`, `executedOnly` (only `executed` satisfies them), `policyDigest`, `repository`, `referenceCommit` |
| `note` | the note, byte for byte |
| `verdict` | `accept` or `refuse` |
| `reason` | for a refusal, the word from the list above |
| `history` | with a retired key: `parents` of each commit, and `lastSigned`, the last commit each key may vouch for. Work out `covers` from it and compare |

Copy the folder at a commit you name, and run every case in your tests. If your
reader refuses a case that says `accept`, list it. If it accepts one that says
`refuse`, it is wrong. The keys are made from public text and sign nothing else.

The size limit has no vector, because its file would be larger than all others
together. The vectors use ed25519 keys. A note can also be signed with an SSH key;
`signer.algorithm` is then `ssh`, and the signature is an OpenSSH signature of the
same bytes with the namespace `warden-provenance`. A reader that does not support
this refuses such a note.
