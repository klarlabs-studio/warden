# The format of a warden note, version 2

> **Not in use yet.** No released warden writes or accepts this format. It is
> published first, so that other tools can build and test a reader before any
> such note exists. [Format 1](note-format.md) is what warden writes today.

A note in format 2 can be checked with three standards and no warden: Git, a
[DSSE](https://github.com/secure-systems-lab/dsse) envelope, and an
[in-toto statement](https://github.com/in-toto/attestation). The reasons are in
[ADR 0023](adr/0023-the-note-is-a-signed-statement.md).

- **Definition:** [`provenance-v2.schema.json`](../internal/domain/schema/provenance-v2.schema.json),
  JSON Schema 2020-12. It describes the payload of the envelope.
- **Test vectors:** [`testdata/statement-v2`](../testdata/statement-v2).

## Where it is

On the commit it is for, under `refs/notes/warden`, as in format 1. There is one
note per commit. A note with a `payloadType` is an envelope; any other is format 1.

## How to check a note

Do these in order, and refuse at the first that fails. The word in brackets is the
reason the test vectors use.

1. The note is one JSON object with exactly `payloadType`, `payload` and
   `signatures`. No key appears twice, and nothing follows the object. (`envelope`)
2. `payloadType` is `application/vnd.in-toto+json`. (`payload-type`)
3. There is a signature (`unsigned`), and one of them is by a key you pinned
   (`signer`). It covers DSSE's encoding of the type and the payload bytes.
   `keyid` is only a hint: match the key itself. A retired key counts only on the
   last commit it may vouch for and that commit's ancestors, which Git tells you.
   (`retired-signer`)
4. The payload is one JSON object, again with no key twice and nothing after it.
   `predicateType` is `https://warden.klarlabs.de/provenance/v2`
   (`predicate-type`), and the object matches the schema. (`schema`)
5. The subject is the full id of the commit you ask about (`commit`), and `tree`
   is that commit's tree. (`tree`)
6. `kind` is `gate` (`kind`), `scope.kind` is `full` (`scope`), and no step is
   `notRechecked`. (`not-rechecked`)
7. What you require yourself holds: a step ran and was not `skipped`
   (`required-step`), the policy digest is the one you pinned (`policy`), or
   `reference` names the target branch's current tip and no missing step.
   (`reference`)
8. `finishedAt` is not before `startedAt` (`schema`), not more than five minutes
   in the future (`future`), and not older than you allow. (`too-old`)

**Never read the payload before step 3 holds, and never skip a field you do not
know.** A reader may refuse more than this. It must not accept what this refuses.

## Fields of the predicate

| Field | Meaning |
|---|---|
| `kind` | `gate`: warden ran the steps on this commit. `external`: another system reported them. `reattested`: they ran on another commit with the same tree |
| `tree` | tree of the subject's commit |
| `scope` | `full`, or `affected` with the `workspaces` that were checked |
| `steps[]` | the steps, in order. `result` is the verdict: `pass`, or `advisory` for a step that may fail. `outcome` is what warden saw: `executed`, `cached`, `predicted` or `skipped`. `commitScoped` says that the result can depend on more than the tree |
| `policy` | digest of the resolved policy, the branch it was resolved for, and the compliance profile. The same digest means the same policy. Another digest says only that something differs: it also covers the rules this change matched |
| `reference` | warden's comparison with the policy of a target branch, for one commit of that branch |
| `runner` | platform, warden version, the programs the steps' commands start with their digests, the runner's name, and a digest of the user's own settings. A program without a digest was not found. What a script starts by itself is not seen. There are no paths and no values of variables |
| `repository` | URL of the remote, without credentials. The signer's word; a mirror has another one |
| `pushBase`, `diffBase` | where the push started, and what the change was measured from. Only the tip's tree was checked, not each commit in between |
| `runId`, `startedAt`, `finishedAt` | the run, by the clock of the signing machine |
| `signer` | the key the note was signed with. It decides nothing: your pins do |
| `external`, `reattested` | present exactly for that `kind` |
| `details` | more of warden's record, for people and for warden's own reports. Nothing in it may change a verdict, so its content can grow without a new version |

**The tree is not in the subject on purpose.** in-toto lets two sets of digests
match when any one of them does. A tree there would make the note fit every
commit with that tree.

## Versions

The version is the number in `predicateType`. Except inside `details`, a field,
a value or a meaning is never added, changed or removed without a new number.
Refuse a number you do not know.

## Test vectors

Each file in `testdata/statement-v2` is one case:

| Key | Content |
|---|---|
| `description` | what the case is |
| `question` | what the reader asks and knows by itself: `commit`, `tree`, `keys`, `retiredKeys` (`covers`: whether Git says the key may vouch for the commit), `now`, `maxAgeSeconds`, `requiredSteps`, `policyDigest`, `referenceCommit` |
| `note` | the note, byte for byte |
| `verdict` | `accept` or `refuse` |
| `reason` | for a refusal, the word from the list above |

Copy the folder at a commit you name, and run every case in your tests. If your
reader refuses a case that says `accept`, list it. If it accepts one that says
`refuse`, it is wrong. The keys are made from public text and sign nothing else.

The vectors use ed25519 keys. warden also signs with SSH keys; `signer.algorithm`
is then `ssh`, and the signature is an OpenSSH signature of the same bytes with
the namespace `warden-provenance`. A reader may support ed25519 only and refuse
the others.
