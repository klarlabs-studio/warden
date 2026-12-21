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
2. Stop signing with the old key.
3. Find the last commit the old key gated on the branch, and move the key:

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
