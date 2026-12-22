# Rotating and revoking a signing key

A repository that commits a `trusted_keys` roster has said which signers count.
`warden doctor`, `audit`, `evidence`, `fleet` and `axi` judge every note against
the roster committed at the branch tip ([ADR 0014](adr/0014-doctor-judges-signers-under-a-roster.md)).
So when a key leaves the roster, every note it signed stops counting, unless
you say how far its signatures still reach.

There are two ways to take a key off the roster. Choose by what you know about
the key.

| change | effect on history | use when |
|---|---|---|
| move it to `retired_keys` with `last_signed` | notes on `last_signed` and its ancestors stay verified; notes on any later commit are refused | **rotation**: the key is retired, not suspected |
| delete it outright | every note it signed is refused | **revocation**: the key is, or may be, compromised |

## Rotation

1. Make the new key a signer: add its fingerprint (`warden key show` on the
   new machine or runner) to `trusted_keys` in a reviewed change.
2. **Re-attest the open gaps before you retire the old key** (see below):
   on the branch, run `warden reattest --all --push` from a machine whose key
   stays trusted.
3. Stop signing with the old key.
4. Find the last commit the old key gated on the branch, and move the key:

```yaml
trusted_keys:
  - <new fingerprint>
retired_keys:
  - key: <old fingerprint>
    last_signed: <full commit id>   # the last commit this key may vouch for
```

`last_signed` must be a full commit id, not a branch name or an abbreviation:
the bound must not move when a branch does. It is judged by **ancestry**. A
note the retired key signed counts on `last_signed` and on every commit it
descends from, and on nothing else. The note's own timestamp plays no part,
because the key being judged wrote it.

A retired key also stays a valid source for `warden reattest` and for doctor's
"reattestable" hint, within the same bound.

### Why squash merges need step 2

A squash merge carries no note of its own. Its proof is the note on the pull
request's head, P, which `reattest` carries over. P lives on the PR branch, so
it is **never** `last_signed` or one of its ancestors on the trunk.

After the rotation, a note the old key wrote on P therefore vouches for
nothing. Every squash whose only proof is such a note stops being
reattestable, and doctor reports it as unverified ("tree gated at P by
untrusted key …").

A squash that already carries a re-attestation is not affected, provided the
re-attestation is signed by:

- a key that stays trusted; or
- the old key, with `last_signed` set at or after that squash.

So run `warden reattest --all --push` before step 4. Then commit the
rotation.

Through `extends:`, `retired_keys` union like `trusted_keys`. If a base and a
child both retire the same key, the base's bound wins, so a child cannot
extend a retired key's reach in a diff that does not look like a trust change.

## Revocation

Delete the key from `trusted_keys` (and from `retired_keys`, if it is there).
Every note it signed is refused from then on, so `doctor --ci` reports each of
those commits as drift until it is re-gated under a key the roster names.
That cost is the point: if a key may be compromised, nothing it signed can
be told apart from what an attacker signed with it.

## The residual risk of retiring instead of revoking

Notes live outside commit history. A retired key that leaks later could sign a
**new** note for an old commit that never had one, and that note would count
if the commit is within `last_signed`'s ancestry. A bypassed commit would then
read as verified. warden does not try to anchor notes in time. If a retired
key's safekeeping is in doubt, revoke it: delete it outright and pay the
re-gating cost above.

## Rollout: release first, config second

`retired_keys` is a configuration field that older wardens refuse, because a
`.warden.yaml` is read with strict field matching. Commit it only after every
machine and CI job that reads the repository's configuration runs a warden
that knows the field. Until then, a rotation is the revocation row above.

## Which commands apply retired keys

`doctor`, `audit`, `evidence`, `fleet`, `reattest`, `attest`, `verify` and
`verify --range` all apply the same rule: a retired key vouches only for its
`last_signed` and that commit's ancestors. `verify --range` reads
`retired_keys` from the base ref, as it does `trusted_keys`, so a branch
cannot retire a key for its own commits. A pinned `--key` replaces the roster,
retired keys included.
`reattest` leaves a note signed by a retired key alone while it is within the
key's bound, so a sweep after the rotation, from any machine, rewrites only
what doctor reports as broken.

A caller that pins its signers passes each retired key itself:
`--retired-key <fingerprint>@<last_signed>`, repeatable, from the same
trusted source as its `--key` (for Kiln, operator configuration). The `tree`
and `equivalent` proof keys always need such pins, because they never read
the roster (#501). `verify --commit` (the commit key), `verify --range` and
`attest` take `--retired-key` as well (#503): it is a pin like `--key`, so
with either one the checkout's roster (for a range, the base's) is not read.
A note the retired key signed is trusted, or a proof it signed lent, only on
its `last_signed` or an ancestor of it, read over hash-verified objects, and
a retired key that signed nothing here vouches for nothing on its own.
Without the pin, a caller's `--key` refuses the retired key's notes, and a
reuse is proven again.
