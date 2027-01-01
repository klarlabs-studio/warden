#!/usr/bin/env bash
# Check a commit's warden note without warden: git, jq (1.7 or later), openssl (1.1.1+)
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

# A value reaches another tool only when all of it has the expected form. The
# comparison is made inside jq, because the shell drops trailing newlines and
# ssh-keygen and openssl read lines, tabs, options and comments their own way.
matches() { jq -e --arg f "$1" --arg re "\\A($2)\\z" '.[$f] | type == "string" and test($re)' "$tmp/note" >/dev/null; }
field() { jq -r --arg f "$1" '.[$f]' "$tmp/note"; }
# Text from the note is printed with control and format characters escaped
# (ESC becomes %1B), so that a name cannot steer the terminal.
clean='def clean: gsub("(?<c>[\\p{Cc}\\p{Cf}\\x{2028}\\x{2029}])"; .c | @uri);'
base64='([A-Za-z0-9+/]{4})*([A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=)?'
sshtype='ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(256|384|521)|sk-ssh-ed25519@openssh\.com|sk-ecdsa-sha2-nistp256@openssh\.com'

# 1. The note names this commit.
jq -e --arg sha "$sha" '.commit_sha == $sha' "$tmp/note" >/dev/null || refuse "the note does not name commit $sha"

# 2. The evidence is there and its links hold.
jq -e '.evidence as $e
  | ($e | type == "array" and length > 0)
    and .evidence_chain_root == $e[0].hash
    and all(range(1; $e | length); $e[.].previous_hash == $e[. - 1].hash)' \
  "$tmp/note" >/dev/null || refuse "the evidence chain is missing or broken"

# 3. The signature covers the note without these four fields, written as Go
#    writes JSON: compact, same field order, and < > & U+2028 U+2029 escaped.
jq -e '[.. | strings, (objects | keys[])] | any(test("\\x7f")) | not' "$tmp/note" >/dev/null ||
  unjudged "the note contains a DEL character, which jq and Go write differently"
if [ "$(echo 12345678901234567 | jq -c .)" != 12345678901234567 ] && grep -Eq '[:,[][[:space:]]*-?[0-9]{16}' "$tmp/note"; then
  echo "this $(jq --version) rounds the large numbers in this note, so its signature cannot be checked; use jq 1.7 or later" >&2
  exit 2
fi
jq -cj 'del(.signature, .timings, .tree_scope, .carried_original)' "$tmp/note" |
  sed -e 's/</\\u003c/g' -e 's/>/\\u003e/g' -e 's/&/\\u0026/g' \
    -e $'s/\xe2\x80\xa8/\\\\u2028/g' -e $'s/\xe2\x80\xa9/\\\\u2029/g' |
  tr -d '\n' >"$tmp/payload"
jq -e '(.signature // "") != ""' "$tmp/note" >/dev/null || refuse "the note is not signed"
matches signature "$base64" || refuse "the signature is not one line of base64"
field signature | openssl base64 -d -A >"$tmp/sig"

case "$(jq -c '.algorithm // ""' "$tmp/note")" in
'""') # warden's own ed25519 key: 32 raw bytes, base64
  matches public_key "$base64" || refuse "the public key is not one line of base64"
  field public_key | openssl base64 -d -A >"$tmp/raw"
  [ "$(wc -c <"$tmp/raw" | tr -d ' ')" = 32 ] || refuse "the public key is not an ed25519 key"
  signer=$(openssl dgst -sha256 -r "$tmp/raw" | cut -c1-16)
  # The fixed DER header of an ed25519 public key, then the key.
  { printf '\x30\x2a\x30\x05\x06\x03\x2b\x65\x70\x03\x21\x00'; cat "$tmp/raw"; } >"$tmp/key.der"
  openssl pkey -pubin -inform DER -in "$tmp/key.der" -out "$tmp/key.pem" 2>/dev/null ||
    { echo "this openssl cannot read ed25519 keys; use OpenSSL 1.1.1 or later" >&2; exit 2; }
  openssl pkeyutl -verify -rawin -pubin -inkey "$tmp/key.pem" \
    -in "$tmp/payload" -sigfile "$tmp/sig" >/dev/null 2>&1 || refuse "the signature does not verify"
  ;;
'"ssh"') # an OpenSSH signature (SSHSIG), namespace warden-provenance
  command -v ssh-keygen >/dev/null || { echo "ssh-keygen is not installed" >&2; exit 2; }
  matches public_key "($sshtype) [A-Za-z0-9+/]+={0,2}( [^ [:cntrl:]][^[:cntrl:]]*)?" ||
    refuse "the public key is not one line of the form: type base64 comment"
  # Type and key only: both calls below then read the same two words.
  jq -r '.public_key | split(" ")[:2] | join(" ")' "$tmp/note" >"$tmp/key.pub"
  signer=$(ssh-keygen -lf "$tmp/key.pub" 2>/dev/null | cut -d' ' -f2) || refuse "the public key is not an SSH key"
  { echo "-----BEGIN SSH SIGNATURE-----"; openssl base64 -in "$tmp/sig"; echo "-----END SSH SIGNATURE-----"; } >"$tmp/sig.pem"
  echo "signer namespaces=\"warden-provenance\" $(cat "$tmp/key.pub")" >"$tmp/allowed"
  ssh-keygen -Y verify -f "$tmp/allowed" -I signer -n warden-provenance -s "$tmp/sig.pem" \
    <"$tmp/payload" >/dev/null 2>&1 || refuse "the signature does not verify"
  ;;
*) refuse "unknown signature algorithm $(jq -r "$clean .algorithm | tostring | clean" "$tmp/note")" ;;
esac

# 4. The signer is the one you trust.
[ "$signer" = "$2" ] || refuse "signed by $signer, not by $2"

# 5. Every field is one this script knows and that takes nothing from the
#    claim. A re-attestation, an external run, a partial scope, or a field newer
#    than this script needs more than is checked here.
other=$(jq -r "$clean"'keys_unsorted - ["run_id", "timestamp", "warden_version", "commit_sha",
  "covers_from", "agent", "steps_run", "environments", "step_platforms", "observations", "contracts",
  "matched_rules", "evidence_chain_root", "evidence", "deadlines_ms", "dependencies",
  "dependencies_drifted", "agent_trace", "profile", "step_outcomes", "approval",
  "authorship", "timings", "tree_scope", "public_key", "signature", "algorithm"]
  | join(", ") | clean' "$tmp/note")
[ -z "$other" ] || unjudged "the note has $other"

echo "verified: $sha, signed by $signer"

# What the record says of each step: the status in the evidence, then the
# outcome when the note has one. The gate can pass without a step's own pass.
steps=$(jq -r "$clean"'. as $n
  | ["pass", "fail", "needs_approval", "advisory"] as $status
  | [.steps_run // [] | .[] as $s
     | {s: $s,
        status: ([$n.evidence[].kind | select(. as $k | $status | any($s + "." + . == $k))]
                 | last // "no result" | ltrimstr($s + ".")),
        outcome: ($n.step_outcomes[$s].outcome // null)}
     | .text = .s + " (" + ([.status, .outcome] | map(select(. != null)) | unique_by(.) as $u
                            | if ($u | length) == 1 then $u[0] else join(", ") end) + ")" | .text |= clean
     | .passed = (.status == "pass" and (.outcome | . == null or . == "executed" or . == "cached" or . == "predicted"))]
  | "steps recorded: " + (map(.text) | join(", ")),
    (map(select(.passed | not) | .text) | select(length > 0)
      | "not a pass of the check itself: " + join(", "))' "$tmp/note")
echo "$steps"
jq -e 'has("step_outcomes")' "$tmp/note" >/dev/null ||
  echo "the note does not say whether a step ran or was skipped"
uncovered=$(jq -r '[("timings", "tree_scope") as $f | select(has($f)) | $f] | join(", ")' "$tmp/note")
[ -z "$uncovered" ] || echo "not covered by this check: $uncovered"
