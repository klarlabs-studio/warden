#!/usr/bin/env bash
# Check a commit's warden note without warden: git, jq (1.7+), openssl (1.1.1+)
# and, for a note signed with an SSH key, ssh-keygen. docs/note-format.md
# explains each step.
#
#   scripts/verify-note.sh COMMIT FINGERPRINT
#
# FINGERPRINT is the signer you trust, obtained from somewhere other than the
# note. Fetch the notes first: git fetch origin refs/notes/warden:refs/notes/warden
#
# Exit: 0 verified, 1 refused, 2 usage or a missing tool, 3 not judged here
# (the note makes a claim that only warden can check).
set -euo pipefail
export LC_ALL=C GIT_NO_REPLACE_OBJECTS=1

refuse() { echo "refused: $*"; exit 1; }
unjudged() { echo "not judged: $*; use warden verify"; exit 3; }
[ $# -eq 2 ] && [ -n "$2" ] || { echo "usage: $0 COMMIT FINGERPRINT" >&2; exit 2; }
for tool in git jq openssl; do
  command -v "$tool" >/dev/null || { echo "$tool is not installed" >&2; exit 2; }
done

sha=$(git rev-parse --verify --quiet --end-of-options "$1^{commit}") || refuse "$1 is not a commit here"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
git notes --ref=warden show "$sha" >"$tmp/note" 2>/dev/null || refuse "no warden note on $sha"
jq -es 'length == 1 and (.[0] | type == "object")' "$tmp/note" >/dev/null 2>&1 || refuse "the note is not one JSON object"
field() { jq -r --arg f "$1" '.[$f] // ""' "$tmp/note"; }

# 1. The note names this commit.
[ "$(field commit_sha)" = "$sha" ] || refuse "the note does not name commit $sha"

# 2. The evidence is there and its links hold.
jq -e '.evidence as $e
  | ($e | type == "array" and length > 0)
    and .evidence_chain_root == $e[0].hash
    and all(range(1; $e | length); $e[.].previous_hash == $e[. - 1].hash)' \
  "$tmp/note" >/dev/null || refuse "the evidence chain is missing or broken"

# 3. The signature covers the note without these four fields, written as Go
#    writes JSON: compact, same field order, and < > & U+2028 U+2029 escaped.
jq -cj 'del(.signature, .timings, .tree_scope, .carried_original)' "$tmp/note" |
  sed -e 's/</\\u003c/g' -e 's/>/\\u003e/g' -e 's/&/\\u0026/g' \
    -e $'s/\xe2\x80\xa8/\\\\u2028/g' -e $'s/\xe2\x80\xa9/\\\\u2029/g' |
  tr -d '\n' >"$tmp/payload"
[ -n "$(field signature)" ] || refuse "the note is not signed"
field signature | openssl base64 -d -A >"$tmp/sig" || refuse "the signature is not base64"

case "$(field algorithm)" in
"") # warden's own ed25519 key: 32 raw bytes, base64
  field public_key | openssl base64 -d -A >"$tmp/raw" || refuse "the public key is not base64"
  [ "$(wc -c <"$tmp/raw" | tr -d ' ')" = 32 ] || refuse "the public key is not an ed25519 key"
  signer=$(openssl dgst -sha256 -r "$tmp/raw" | cut -c1-16)
  # The fixed DER header of an ed25519 public key, then the key.
  { printf '\x30\x2a\x30\x05\x06\x03\x2b\x65\x70\x03\x21\x00'; cat "$tmp/raw"; } >"$tmp/key.der"
  openssl pkey -pubin -inform DER -in "$tmp/key.der" -out "$tmp/key.pem" 2>/dev/null ||
    { echo "this openssl cannot read ed25519 keys; use OpenSSL 1.1.1 or later" >&2; exit 2; }
  openssl pkeyutl -verify -rawin -pubin -inkey "$tmp/key.pem" \
    -in "$tmp/payload" -sigfile "$tmp/sig" >/dev/null 2>&1 || refuse "the signature does not verify"
  ;;
ssh) # an OpenSSH signature (SSHSIG), namespace warden-provenance
  command -v ssh-keygen >/dev/null || { echo "ssh-keygen is not installed" >&2; exit 2; }
  field public_key >"$tmp/key.pub"
  signer=$(ssh-keygen -lf "$tmp/key.pub" | cut -d' ' -f2) || refuse "the public key is not an SSH key"
  { echo "-----BEGIN SSH SIGNATURE-----"; openssl base64 -in "$tmp/sig"; echo "-----END SSH SIGNATURE-----"; } >"$tmp/sig.pem"
  echo "signer namespaces=\"warden-provenance\" $(cut -d' ' -f1,2 "$tmp/key.pub")" >"$tmp/allowed"
  ssh-keygen -Y verify -f "$tmp/allowed" -I signer -n warden-provenance -s "$tmp/sig.pem" \
    <"$tmp/payload" >/dev/null 2>&1 || refuse "the signature does not verify"
  ;;
*) refuse "unknown signature algorithm $(field algorithm)" ;;
esac

# 4. The signer is the one you trust.
[ "$signer" = "$2" ] || refuse "signed by $signer, not by $2"

# 5. Every field is one this script knows and that takes nothing from the
#    claim. A re-attestation, an external run, a partial scope, or a field newer
#    than this script needs more than is checked here.
other=$(jq -r 'keys_unsorted - ["run_id", "timestamp", "warden_version", "commit_sha",
  "covers_from", "agent", "steps_run", "environments", "observations", "contracts",
  "matched_rules", "evidence_chain_root", "evidence", "deadlines_ms", "dependencies",
  "dependencies_drifted", "agent_trace", "profile", "step_outcomes", "approval",
  "authorship", "timings", "tree_scope", "public_key", "signature", "algorithm"]
  | join(", ")' "$tmp/note")
[ -z "$other" ] || unjudged "the note has $other"

echo "verified: $sha, signed by $signer"
echo "steps the note lists: $(jq -r '.steps_run // [] | join(", ")' "$tmp/note")"
