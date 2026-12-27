#!/usr/bin/env bash
# push-detection-test.sh WARDEN
#
# Tries warden's hook with a real `git push`: a dry run publishes nothing, a
# push whose git is killed publishes nothing, and a plain push publishes. CI
# runs it on Windows, where the end-to-end suite does not run (#576). It runs in
# any bash, Git for Windows' own included, in a temporary folder with its own
# warden settings.
set -u
warden=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
work=$(mktemp -d) && [ -d "$work" ] || { echo "cannot create a temporary folder" >&2; exit 1; }
trap 'rm -rf "$work"' EXIT
export WARDEN_CONFIG_DIR=$work/config GIT_CONFIG_GLOBAL=$work/gitconfig GIT_CONFIG_NOSYSTEM=1
unset WARDEN_HOOK
PATH=$(dirname "$warden"):$PATH
mkdir "$WARDEN_CONFIG_DIR"
git config --global user.name t
git config --global user.email t@localhost
git config --global init.defaultBranch main
git config --global core.autocrlf false
bad=0

check() { # NAME, and the result of the command before it
  if [ "$2" = 0 ]; then echo "ok    $1"; else echo "FAIL  $1"; bad=1; sed 's/^/      /' "$work/out"; fi
}
# published is all that the remote has. Each check compares with the moment just
# before it, so one failure does not cause the next.
published() { git -C "$work/remote.git" for-each-ref --format='%(refname) %(objectname)'; }

git init -q --bare "$work/remote.git"
git init -q "$work/repo"
cd "$work/repo" || exit 1
git remote add origin "$work/remote.git"
# The step says that it runs, and waits as long as the file "slow" is there.
cat > .warden.yaml <<'YAML'
commands: { unit: "sh step.sh" }
steps: { pre_push: [unit] }
YAML
printf 'touch "%s/at"\nn=0\nwhile [ -e "%s/slow" ] && [ $n -lt 200 ]; do sleep 0.1; n=$((n+1)); done\n' "$work" "$work" > step.sh
git add . && git commit -q -m a
# The hook runs the warden on PATH, which is WARDEN; the pin only has to be a release.
"$warden" init --pin v0.56.1 > "$work/out" 2>&1
check "warden init" $?
git push -q --no-verify origin main
git switch -q -c topic
git commit -q --no-verify --allow-empty -m b

before=$(published)
git push --dry-run origin topic > "$work/out" 2>&1
check "a dry run whose checks pass succeeds" $?
grep -q "dry run: nothing was published" "$work/out"
check "warden says that it is a dry run" $?
[ "$(published)" = "$before" ]
check "a dry run publishes nothing" $?

git commit -q --no-verify --allow-empty -m c
rm -f "$work/at"
touch "$work/slow"
before=$(published)
git push origin topic > "$work/out" 2>&1 &
push=$!
for _ in $(seq 300); do [ -e "$work/at" ] && break; sleep 0.1; done
# Only git goes, as when somebody ends that process. In Git for Windows' bash
# kill also ends what git started, and no gate would be left to say anything.
if [ -r "/proc/$push/winpid" ]; then
  taskkill //F //PID "$(cat "/proc/$push/winpid")" > /dev/null
else
  kill -9 "$push"
fi
wait "$push" 2> /dev/null
for _ in $(seq 100); do grep -q "is gone" "$work/out" && break; sleep 0.1; done
grep -q "git push that started this gate is gone" "$work/out"
check "a gate whose git push was killed stops and says why" $?
rm -f "$work/slow"
# Time for a gate that went on to publish: little for one that said it stopped.
if grep -q "is gone" "$work/out"; then wait_for=20; else wait_for=300; fi
for _ in $(seq $wait_for); do [ "$(published)" = "$before" ] || break; sleep 0.1; done
[ "$(published)" = "$before" ]
check "a killed push publishes nothing" $?

git push origin topic > "$work/out" 2>&1
pushed=$?
head=$(git rev-parse HEAD)
[ $pushed = 0 ] && [ "$(git -C "$work/remote.git" rev-parse refs/heads/topic)" = "$head" ] &&
  git -C "$work/remote.git" notes --ref=warden show "$head" > "$work/note" 2>&1
check "a plain push publishes the commit and its note" $?

exit $bad
