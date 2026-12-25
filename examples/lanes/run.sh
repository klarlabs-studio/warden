#!/bin/sh
# Fast, required and optional test lanes with what warden already has (#545).
#
# Builds a throwaway repository in DIR (default: a new temporary directory)
# with its own HOME, warden config directory and signing key, and a local bare
# remote. Nothing outside DIR is read or written; no real key is used and
# nothing is pushed anywhere. Each scene prints what somebody who sees only the
# result gets. The steps are shell one-liners, so no toolchain is needed.
#
#   sh examples/lanes/run.sh [DIR]
set -eu

DIR=${1:-$(mktemp -d "${TMPDIR:-/tmp}/warden-lanes.XXXXXX")}
mkdir -p "$DIR/home" "$DIR/cfg"
export HOME="$DIR/home" WARDEN_CONFIG_DIR="$DIR/cfg" GIT_CONFIG_NOSYSTEM=1
git init -q --bare -b main "$DIR/remote.git"
git init -q -b main "$DIR/repo"
cd "$DIR/repo"
git config user.name warden-lanes-example
git config user.email warden-lanes-example
git remote add origin "$DIR/remote.git"

config() { # $1: pre_push steps, $2: slow command, $3: slow budget
  cat > .warden.yaml <<EOF
steps:
  pre_commit: [fast]          # fast lane: seconds, on every commit
  pre_push: [$1]              # required lane: decides the push
commands:
  fast: "true"
  unit: "test -f unit.ok"
  slow: "$2"
  mutation: "echo 'mutation score 61%, below 70%'; exit 1"
timeouts:
  fast: "5s"
  slow: "$3"
advisory: [mutation]          # optional lane: shown, never decides
EOF
}
commit() { git add -A && git commit -q --no-verify -m "$1"; }
scene() { printf '\n== %s\n' "$*"; }
show() { printf '$ %s\n' "$*"; "$@" </dev/null 2>&1 | sed 's/^/  /' || true; }

config "fast, unit, slow, mutation" "sleep 1" "30s"
: > unit.ok
commit "lanes"
KEY=$(warden key show | sed -n 's/^fingerprint: *//p')

scene "1. fast lane: pre-commit runs only the fast step"
show warden run pre-commit

scene "2. fresh pass: required steps pass; the optional step fails and reads 'advisory', never 'pass'"
show warden run pre-push --attest-only
PASSED=$(git rev-parse HEAD)
show warden verify --commit "$PASSED" --key "$KEY"

scene "3. stale: a later commit is not covered by its parent's pass"
echo x > later.txt; commit "later"
show warden verify --key "$KEY"

scene "4. missing: a merge the forge made has no note (no gate saw it)"
git checkout -q -b side "$PASSED"; echo y > side.txt; commit "side change"
git checkout -q main
git -c user.name=forge merge -q --no-ff --no-verify -m "Merge branch 'side'" side
show warden verify --key "$KEY"

scene "5. timed out on warden's budget: no note; the timings say 'timed_out', not 'fail' (ADR 0019)"
config "fast, unit, slow, mutation" "sleep 5" "1s"; commit "slow over its budget"
show warden run pre-push --attest-only

scene "6. timed out on the tool's own limit (go test's 10 minutes): to warden a plain failure. GAP: only the tool's text tells"
config "fast, unit, slow, mutation" "echo 'panic: test timed out after 10m0s'; exit 2" "30s"; commit "tool limit"
show warden run pre-push --attest-only

scene "7. a known-wrong candidate fails its required step: no note, no verify"
config "fast, unit, slow, mutation" "sleep 1" "30s"; rm unit.ok; commit "wrong candidate"
show warden run pre-push --attest-only
show warden verify --key "$KEY"

scene "8. changed policy: 'unit' dropped from the required lane. Plain verify accepts it with no base policy to compare; against a target (HEAD~1 stands in for the branch it targets) verify names 'unit'"
: > unit.ok; config "fast, slow, mutation" "sleep 1" "30s"; commit "drop unit"
show warden run pre-push --attest-only
show warden verify --key "$KEY"
show warden verify --key "$KEY" --against HEAD~1
show warden why

scene "9. skipped: 'review' with no agent. Without a profile the note lists it like a step that ran. GAP: only a profile records the difference"
config "fast, unit, review" "sleep 1" "30s"; commit "review, no agent"
show warden run pre-push --attest-only
show warden why

printf '\nThe repository is in %s; remove it when done.\n' "$DIR"
