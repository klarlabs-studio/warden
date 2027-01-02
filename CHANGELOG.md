# Changelog

All notable changes to warden are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and warden adheres to
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- **`warden version` and `warden doctor` say when a newer release is out** ([#592](https://github.com/klarlabs-studio/warden/issues/592)), and when a release in between fixes a security problem. At most once a day, only for a person at a terminal, never in CI, a git hook or a gate; only public release data is asked, and nothing about you is sent. `WARDEN_UPDATE_CHECK=off` or `update_check: false` switches it off.
- **`warden reattest --check --source <head>` says before a merge whether `reattest` would carry the head's gate over** ([#600](https://github.com/klarlabs-studio/warden/issues/600)), why not, and which steps it would run again. It writes nothing; `--tree` adds the check of the tree the merge would have.

### Fixed

- `warden verify` and `warden attest` on a re-attestation copy the history
  once instead of once for every check that walks it. What they check is
  unchanged.

## [0.61.0] - 2027-01-01

v0.61.0 lets a repository say which checks run at a push, which run on a schedule or
before a release, and on which platform a result counts. A release job can ask
whether a commit may be released, quick checks can run before the gate queue, and a
tool can read a checkout's provenance without changing it.

**Upgrade notes.** Nobody has to change a configuration. Everything new starts with a
setting, a command or a flag that you add.

One exception: if your `.warden.yaml` already lists steps under `steps.schedule` or
`steps.release` (older versions ignored them), they now count. The push and its commit
status name the ones they did not run as `not run here`, and `verify --against` or
`--range` names those the target lists and a commit no longer does, which
`--require-reference-steps` turns into a failure. Otherwise no push and no `verify`
that passed before is refused now.

To use the new settings, in this order:

1. **Upgrade every machine that runs or verifies the gate,** CI pins included, then
   run `warden hooks repin v0.61.0` in each clone. Older versions refuse
   `platforms:` and `light_steps:`, and cannot verify the note of a repository that
   declares a platform. Without a declared platform, notes are as before.
2. **Then add what you want:**

| setting, command or flag | default | what it does |
|---|---|---|
| `steps.schedule`, `steps.release` | none | checks a push does not run; `warden run schedule` or `warden run release` runs them |
| `platforms:` | none: a result counts wherever the step ran | holds a command step to one `os/arch`; for two platforms, name two steps |
| `light_steps:` | none: every step waits for the queue | pre-push steps that run before the queue of `pre_push_prefix` |
| `warden run schedule`, `warden run release` | not run by itself | warden has no scheduler: your scheduler or release job calls them |
| `warden verify --release` | off | needs `--key`; exit 0 only when the release condition is met |
| `--against` (with `--release`) | off: the release steps are read from the commit itself | also requires every release step of the target branch; give it in a release job |
| `--max-age` (with `--release`) | `0`: any age | how old the runs that count may be, such as `72h` |
| `warden attest --read-only` | off | reads a checkout without changing it |

### Added

- **`verify --against` also covers the release and schedule lists** and their platforms ([ADR 0025](docs/adr/0025-check-lanes.md)). It names a check the target lists that the commit no longer lists there, or counts on another platform; `--require-reference-steps` fails on it, and `--range` does the same against its BASE.
- **Checks at another time** ([#545](https://github.com/klarlabs-studio/warden/issues/545), [ADR 0025](docs/adr/0025-check-lanes.md)). `steps.schedule` and `steps.release` list checks a push does not run. The push, its commit status and the agent surfaces say `not run here`, never passed, and `verify --against` names a step moved there from the push.
- **`warden run schedule` and `warden run release`** run those checks on the checked-out commit, with the configuration committed in it. Each publishes a signed result, passed or not, to `refs/notes/warden-lane/<os>-<arch>` of the machine that ran it, apart from the push's note. A signing key is required. A step this machine cannot run is named and left to another one; with nothing left to run, the command exits 78. A release run is built without the build cache.
- **`warden verify --release --commit <sha> --key <fingerprint>`** asks whether a commit may be released: every step of `steps.release`, as that commit lists them, passed on exactly that commit in runs signed by a pinned key. It reads the results of every machine, per step and platform the newest one counts, and a remote that cannot be asked is not met. Without `--against` the list of release steps comes from the commit itself, so a release job should give `--against origin/main`: every release step of that branch must then have passed too, and a branch that cannot be read is not met.
- **`platforms:` holds a command step to one `os/arch`.** With container execution, warden asks the engine for a `linux/amd64` or `linux/arm64` container. A push stops where a listed step cannot run on its platform (exit 78), the note records the platform, and `verify --against` names a step moved to another one.
- **Light steps run before the gate queue** ([ADR 0026](docs/adr/0026-light-steps-before-the-queue.md)). `light_steps:` names the pre-push steps that need no slot; the queue is entered for the rest only when they pass. A step that can change files still waits, and warden warns when a light step takes more than two minutes.
- **`warden attest --read-only`** for a checkout you only want to read. Nothing is fetched or written, no program the checkout's Git configuration names is run, and the signature is checked as always. Trust comes from `--key` and `--retired-key` alone, never from the checkout's `.warden.yaml`; `--sign` is not available, and Git settings passed in the environment are ignored, on purpose.

## [0.60.1] - 2026-12-31

v0.60.1 reads the answers of `git`, `gh` and your scanner from their standard output
only, so a hint or a warning beside an answer no longer changes it. With git 2.54 and
`GIT_GRAFT_FILE` set, one such hint made `security-scan` count every finding as new,
and let `rebase` pass a shallow clone it had not checked.

**Upgrade notes.** Nobody has to change a configuration, and notes stay as they are.
Three things are stricter, and can stop a push that passed before:

1. **A shallow clone that cannot be checked fails `rebase`,** also when git prints a
   hint. Run `git fetch --unshallow` with your remote.
2. **A base name that git calls ambiguous is refused,** for example when a local branch
   is named `origin/main`. Rename that branch, or name the full ref in
   `security_scan.base`, such as `refs/remotes/origin/main`.
3. **In a container, the pinned scanner version must be the one the scanner answers
   with.** A warning that names the pinned version no longer satisfies the pin. Put the
   pinned version into the image.

### Fixed

- **A hint or a warning from git is no longer read as part of its answer** ([#607](https://github.com/klarlabs-studio/warden/issues/607)). With `GIT_GRAFT_FILE` set, git 2.54 prints a deprecation hint, and warden read it as part of a commit id: the base could not be scanned, every finding counted as new, and the gate failed. The other way round, `rebase` did not recognize a shallow clone and passed it as `skipped`; it now fails it, as it does without the hint. `security-scan` compares only against a full commit id, and refuses a base name git calls ambiguous.
- **The same for `gh` and for a scanner's version.** An update notice from `gh` could break the CI status, and be reported as the link of the pull request warden had just opened. A warning naming a version was read as the installed scanner's: it could refuse the pinned version, or, in a container, pass another one. warden reads stdout; a scanner that prints its version on stderr only is still read there.

## [0.60.0] - 2026-12-28

v0.60.0 makes the `credentials` step recognise the kinds of private keys and the
spellings of tokens it missed, and stops reporting a private key where only the header
line of one is quoted.

**Upgrade notes.** Nobody has to change a configuration, and notes stay as they are.

1. **A push can be stopped that passed before:** one that adds a key or a token
   listed below. A made-up token in angle brackets, such as a placeholder behind the
   `xoxb-` of a Slack bot token, can stop one too. The message says how to get it out.
2. **To know whether such a key or token was pushed earlier,** scan the history once with
   your scanner, and revoke what it finds. Look first for age keys, which have no password,
   and for PGP and PuTTY keys, which can be stored without one.

### Fixed

- **`credentials` recognises the kinds of private keys it missed.** Since v0.19.0 it knew
  OpenSSH, RSA, EC and DSA keys and `BEGIN PRIVATE KEY`. It missed:
  - PGP keys (`BEGIN PGP PRIVATE KEY BLOCK`)
  - PKCS#8 keys with a password (`BEGIN ENCRYPTED PRIVATE KEY`)
  - cosign keys (`BEGIN ENCRYPTED SIGSTORE PRIVATE KEY`)
  - SSH2 keys (`---- BEGIN SSH2 ENCRYPTED PRIVATE KEY ----`)
  - keys with another type in the header, such as `BEGIN ED25519 PRIVATE KEY`
  - PuTTY keys (`PuTTY-User-Key-File-3`) and age keys (`AGE-SECRET-KEY-1`)
  - a key inside `{{ }}`, `${ }` or `$( )`
- **`credentials` recognises tokens in two places where it missed them.** Since v0.19.0
  it missed the tokens of every issuer it knows (GitHub, npm, AWS, Slack, Stripe, OpenAI,
  Anthropic, Google):
  - right behind a line break or another sign that is written out, such as `\n`, `%0A` or
    `\u000a`
  - inside `${ }`, `$( )`, `{{ }}` or `< >`, for example as the default of a variable:
    `${TOKEN:-…}`. The name of a variable alone is no finding, as before.

  A Google key that ends in `-` was missed too. OpenAI project, service account and admin
  keys that contain `-` or `_` could be missed as well, as tests with made-up values show.
- **A private key header that is only quoted is no key** (#602). Until now the header line
  alone was reported, for example in a changelog. Now key text has to follow it, on the
  same line or the next ones, also with written-out line breaks such as `\n`. When that
  is not clear, the finding stays.

**Not recognised:** key text that starts more than 10 lines behind its header when there
is no footer, a header that is itself written differently (`BEGIN%20PRIVATE%20KEY`), and
a key in a binary format.

## [0.59.0] - 2026-12-28

v0.59.0 makes the `credentials` step read every new commit of a push, not only the
files as they are at its end.

**Upgrade notes.** Nobody has to change a configuration, and notes stay as they are.

1. **A push can be stopped that passed before:** one whose new commits hold a secret
   that a later commit removes. The message names the commit, the file and the line,
   and says how to get the secret out.
2. **To know whether such a commit was pushed earlier,** scan the history once with
   your scanner, and revoke what it finds.

### Fixed

- **`credentials` reads the new commits of a push too.** Until now it read the changed
  files as they are at the end of the branch. A secret that one new commit added and a
  later one removed left with the push unseen. Now each commit that the target of the
  push does not have yet is read for what it adds. Commits on the default branch of any
  of your remotes are not read; a line says how many. The step is never cached any
  more, not even with a `cache:` entry for it, and a gate that passed for one remote is
  not reused for a push to another.
- **`credentials` no longer stops reading at a line over 64 KiB,** and it looks at every
  match in a line. It names the files it did not read because they are over 1 MiB.
- **A finding shows no character of a secret,** only its kind and the issuer's fixed
  prefix, such as `ghp_`. Until now it showed the first 7 characters.

## [0.58.0] - 2026-12-28

v0.58.0 makes pre-commit check what the commit will contain in every form of
`git commit`, and fixes a step that failed and could still be reported as passed. It
also removes the build caches of all worktrees at once, and `warden report` covers
every worktree of a clone.

**Upgrade notes.** Nobody has to change a configuration, and notes stay as they are.

1. **If you commit with `git commit -a`, `git commit FILE`, `--include`, `--only` or
   `-p`:** the pre-commit steps of all earlier versions checked the staged content
   from before, not what was committed. If you run a step only in `pre_commit`, for
   example `credentials`, scan the history once with your scanner.
2. **If your steps run cargo or an agent:** a step could fail, be run again and be
   reported as passed without a word (#597): cargo steps since v0.19.0, agent steps
   in all earlier versions. A note written before cannot show it. If that matters
   for a commit, run the step's command on it again.
3. **If a script reacts to exit code `75`:** warden now waits only for
   golangci-lint's lock. A tool that refuses to start with "could not acquire
   lock", "unable to acquire lock", "another instance is already running" or
   "resource temporarily unavailable (os error 11)" gives a failed step, exit `1`.
4. **`warden clean` removes the run history of the whole clone,** not only of the
   worktree it runs in.

### Fixed

- **Pre-commit checks what the commit will contain, in every form of `git commit`.**
  With `git commit -a`, `git commit FILE`, `--include`, `--only` and `-p`, git keeps
  that content in an index of its own. warden read the repository's normal index
  instead, so the steps saw the content from before. A commit whose content warden
  cannot read is stopped now.
- **A failure after a tool waited for a lock is a failure** (#597). warden took
  cargo's "Blocking waiting for file lock" for a refusal to start, though cargo
  then runs. Real test failures were reported as "could not run: another process
  holds its lock" with exit 75, and a command that failed within a minute was run
  again and passed if a later attempt did. Only golangci-lint's own refusal is
  retried now; a step that a signal ended while it waited names the signal.
- **An agent step that failed before it passed says so** (#597). warden starts a
  failing agent up to three times and did not mention the failures when a later
  attempt passed. The run now warns with the exit codes, and the note's evidence
  chain has one `<step>.failed-attempt` entry for each.
- **`warden report` covers all worktrees of a clone, and all waiting** (#589). Each
  linked worktree had a history of its own, which was lost with the worktree. New
  lines go to one file for the clone, and the old files are still read. A run that
  was stopped now records how long it had waited for its `pre_push_prefix`.
  `warden clean` removes the history of the whole clone.

### Added

- **`warden clean --all` removes the build caches of every worktree of a repository**
  (#584), and leaves one that a run is using. With `--dry-run` it lists them with
  size, last use and worktree. `warden status` shows their total size.

## [0.57.0] - 2026-12-27

v0.57.0 lets a clone carry the result of a pull request over to its merge commit,
stops a push whose queue cannot be used, recognises a dry run on Windows, and keeps
every note when several gates end together.

**Upgrade notes.**

1. **If you use `pre_push_prefix`, check your `config.yaml` before you upgrade.** A
   push that until now ran its gate without the queue, with one line of notice, now
   stops. Two cases may surprise you: the file is a symlink, as dotfile managers
   make it, or the file or its directory is writable by group or others. The
   message says how to repair each.
2. **Rust, with several worktrees of one repository:** the build cache limit of
   5 GiB now covers all worktrees together. To keep all their caches, raise
   `WARDEN_BUILD_CACHE_MAX`.
3. **Rust, with only the pre-commit hook installed:** a commit no longer cleans up
   the build cache. Run `warden clean` now and then.

Everybody else: upgrade as usual. No `.warden.yaml` needs a change, and notes stay
as they are.

### Added

- **A tree scope for every push of a clone.** Set `warden.runnerCommand` in the
  clone's own git config to the absolute path of a program, outside the repository,
  that prints the versions your checks depend on. Warden keeps and shows only a
  digest of them. Each gate then records a tree scope, as with `--proof-key tree --runner`, and
  `warden reattest` without `--runner` uses the same identity. So a merge commit
  can take over the result of its pull request, and only the steps that depend on
  the commit run again. Off by default; the hook does not change.

### Changed

- **A queue that cannot be used stops the push** (#577). If warden cannot use your
  `config.yaml` and the file may name a `pre_push_prefix`, no gate runs, and the
  push stops with exit code `78`, the reason and the repair. A queue program that
  is not installed is still only a notice.
- **An unknown key in `config.yaml` no longer switches the queue off.** Warden
  ignores the key and says so.
- **The build cache limit covers all worktrees of a repository together** (#584).
  Until now each worktree's cache had the 5 GiB limit for itself. After a
  pre-push gate, warden now removes the caches of worktrees whose folder is gone,
  then the least recently used ones until the rest fits. It never removes a cache
  in use, and it prints what it removed and how much. If you use several worktrees
  of a Rust repository and want to keep all their caches, raise
  `WARDEN_BUILD_CACHE_MAX`.
- **A commit's hook no longer cleans up the build cache,** so a commit never waits
  for it. If you installed only the pre-commit hook, nothing limits the cache any
  more: run `warden clean` now and then.

### Fixed

- **Windows: a dry run publishes nothing, and neither does a push that is gone**
  (#576). `git push --dry-run` published the commit and its note there, and a gate
  went on after its `git push` was killed. Warden now finds that `git push` on
  Windows too. Where it cannot, it says so at the push.
- **Gates that end at the same moment keep all their notes** (#588). If two gates
  of one clone, its linked worktrees included, wrote their notes at the same time,
  one of them could be lost without an error, and its commit had to be gated again.
- **A re-attestation gives way to the remote's proof.** If a build machine gated a
  merge while your machine re-attested it, the two notes for that commit
  conflicted, and every later gate in your clone ended with exit code `4`. Your
  clone now takes the remote's note, if a trusted key signed it and it proves the
  commit, and names the note it replaced. Two gates of the same commit are still
  reported as a conflict.
- `warden reattest --push` said "and pushed" also when its note had not reached the
  remote. It now says so and exits with `1`.

## [0.56.1] - 2026-12-27

v0.56.1 changes how warden's build cache for Rust is used: by one run at a
time.

**Upgrade notes.**

1. **If a repository you gate has a `Cargo.toml` at its top, upgrade every
   machine soon.** Then run `warden hooks repin v0.56.1` in each clone whose
   hooks are pinned to a version. The
   [release page](https://github.com/klarlabs-studio/warden/releases/tag/v0.56.1)
   says why.
2. **A run can be slower in such a repository:** if you commit while a gate of the
   same checkout waits or runs, the commit's checks build without the cache, and
   warden says so.

Everybody else: upgrade as usual. No `.warden.yaml` needs a change, and notes
stay as they are.

### Fixed

- **One run at a time uses the build cache.** A run takes the cache before it
  creates its worktree and keeps it until its steps are over. A second run in the
  same checkout does not wait: it builds without the cache. Linked worktrees have
  a cache each. On Linux and macOS, the cache also stays taken while a build of a
  killed run goes on.

## [0.56.0] - 2026-12-27

v0.56.0 prepares a new format for warden's notes: it reads the format, and
nothing writes it yet. `--require-reference-steps` now also refuses a required
step that a change made advisory, and CI can ask for that check.

**Upgrade notes.** Upgrade as usual; an existing `.warden.yaml` needs no
change. In this order:

1. **Everywhere that notes are verified, this release has to be there before the
   next format is written.** That means every machine and every CI job, also one
   that pins an older warden. Versions before 0.55.0 can replace such a note.
2. **If you use `--require-reference-steps`,** a change that made a required step
   advisory is now refused. See "Changed".
3. **If you reuse proofs between commits (`--proof-key tree`),** use one version
   everywhere. As with every release, a proof made by another version is not
   reused, and the checks run again.

### Added

- **warden reads the next format of a note, before anything writes it:** a signed
  in-toto statement that can be checked without warden. There is a
  [description](docs/note-format-v2.md) with a JSON Schema, and test vectors for
  readers in `testdata/statement-v2`. `verify`, `doctor` and the other commands
  accept such a note, and no command replaces one. What warden writes has not
  changed.

  **Upgrade note.** Upgrade every machine and every CI job that verifies notes to
  this release first. A later release will write the new format, and older
  versions refuse it.
- **CI can refuse a branch that drops or softens a step.** The `warden-gate`
  action has the input `require-reference-steps`, and so has the GitLab template,
  together with `reference-branch`. Both are off by default. Without them, CI
  does not fail when a branch removes a step that the target branch requires, or
  makes it advisory.

### Changed

- **`--require-reference-steps` refuses a step that the target branch requires
  and the change made advisory.** A branch could list a step under `advisory:`,
  let it fail and still pass `verify --against` and `verify --range` with this
  flag. The message names the step and the branch, and says what to do. A step
  that is advisory on the target branch itself passes as before (ADR 0020).

  **Upgrade note.** This only concerns you if you use
  `--require-reference-steps`. If verify now refuses a change, make the step a
  normal one again, or make it advisory on the target branch first. Without the
  flag, only the text of the report changes.

### Fixed

- **`--require-reference-steps` counts the steps that a note from
  `reattest --runner` carries.** Such a note lists only the steps it re-ran, so
  verify named the others as missing although they had passed. A carried step
  now counts by the outcome it has in the original note, once both notes are
  verified.
- **The `warden-gate` action accepts a re-attested squash commit whose source is
  on no branch.** It fetched only the notes, and such a note counts only while
  its source commit is there. The action now also fetches
  `refs/warden/attested/*`, where warden keeps those commits.

## [0.55.0] - 2026-12-26

v0.55.0 makes a gate say more about what it did: which steps have nothing
to run, and which hooks of pre-commit, prek or Lefthook ran. A queue that
breaks now stops the push instead of starting the gate at once.
`warden attest --sign` signs only what `warden verify` accepts, and
`warden init` no longer adds a nox scan by itself.

**Upgrade notes.** Upgrade as usual; an existing `.warden.yaml` needs no
change. Three things to know:

1. **If you set `pre_push_prefix`:** a queue that ends before it lets the
   gate run stops the push with exit 75. Push again. If it happens every
   time, repair the queue or take the setting out of `config.yaml`.
2. **If you use `warden attest`:** `--sign` exits with 1 for a note that
   `verify` refuses with the same keys. The summary of an external run is
   `FAILED`, as `verify` says.
3. **Upgrade every warden that verifies notes, CI included.** From this
   release on, warden says so when it meets a note in a newer format. An
   older one calls such a note empty, and its gate can replace it.

### Changed

- **A queue that ends without letting the gate run now stops the push** (#572).
  This only concerns you if you set `pre_push_prefix`. A cancelled, killed or
  broken queue used to start the gate at once, on a machine that was already
  busy, unless you had listed its exit status in
  `pre_push_prefix_cancel_exits`. Now no gate runs, and warden exits with `75`,
  "try again", and names the setting. A queue program that is not installed is
  a notice as before, and the gate runs.

  One case stays as it was: if warden cannot use your `config.yaml`, for example
  because of a key it does not know, it says why and runs the gate without the
  queue (#577).

  A queue that ends early every time, for example at its own time limit, now
  stops every push. A script that starts `warden run pre-push` gets `75` for a
  cancelled wait, where it got `1` before.

- **`warden init` no longer adds a nox scan by itself.** Where nox was installed,
  it wrote a `security-scan` step into the new `.warden.yaml`, and the push of
  everybody without nox then stopped. Now it asks in a terminal, and otherwise
  prints the lines to add. An existing `.warden.yaml` stays as it is, so a scan
  you already have keeps running.

- **A note in a newer format is named as one.** A later warden may write its
  notes as a signed envelope. `verify`, `doctor`, `why`, `audit`, `evidence` and
  `attest` now say "this note is in a newer format; upgrade warden" instead of
  calling it empty or bound to another commit. It is still not accepted, and no
  command replaces it.

- **`warden attest --sign` signs only a note that `verify` accepts** with the same
  `--commit`, `--key`, `--retired-key` and roster. Otherwise it says why and
  exits with 1. Without `--sign` it writes the statement as before.

- **`warden attest --predicate vsa` says what `verify` says.** For a note of an
  external run, or one with steps that never ran on this commit, the summary is
  now `FAILED` and has no level. It was `PASSED` with `WARDEN_SOURCE_GATED`.

- **A gate that passes says which hooks of a hook manager ran and which were
  skipped** (#566), for the steps `warden import` writes: `pre-commit-hooks: the
  tool reports 2 hooks run (…) and 1 skipped (…)`. Before, a skipped hook was
  not mentioned. The line repeats what prek, pre-commit or Lefthook 2.3 printed.
  It is not in the note, because a hook can print a line that looks the same.

- **`warden status` and `warden steps list` say which steps have nothing to
  run** (#567): `lint (built-in; no command, skipped)`. Such a step passes and
  checks nothing, and both commands listed it like any other step. The README
  explains it now. What a gate runs has not changed.

## [0.54.1] - 2026-12-26

v0.54.1 repairs the hooks of a clone that has no warden on `PATH`. They
download the release they are pinned to, and since 0.29.1 that download
ended with a 404 and stopped the commit or push.

**Upgrade notes.** With warden on `PATH`, upgrade as usual. If you come from
0.53.0 or older, follow the notes of 0.54.0 below, with v0.54.1 in place of
v0.54.0.

**Without warden on `PATH`, pin the hooks again in each clone.** A hook that is
already installed keeps the wrong address until then:

```sh
npx @klarlabs-studio/warden@0.54.1 hooks repin v0.54.1
```

With warden on `PATH`, `warden hooks repin v0.54.1` does the same, and the next
gate does it by itself.

### Fixed

- **A hook without warden on `PATH` can download its pinned version again**
  (#573). The address had one "v" too many. Hooks written by 0.29.1 to 0.54.0
  are affected; those written by 0.29.0 and earlier are not.
- **The same download now asks for the right archive on Windows.** It never
  matched a file of the release there. It needs `unzip`, which Git for Windows
  brings along. This part is tested with a simulated Windows only.

## [0.54.0] - 2026-12-26

v0.54.0 fixes a gate that published too much. `warden run pre-push`
started by hand, and `git push --dry-run`, published the commit and could
replace the remote branch. Now they publish nothing. A plain `git push`
after a rebase no longer replaces the remote branch either, and a gate
whose `git push` was killed stops instead of publishing. warden can also
run next to a hook that is already there, such as the one of Git LFS,
takes over prek and Lefthook 2, and keeps a local history of its runs. The
default push gate no longer asks an AI, and a published note can be
checked without warden.

**Upgrade notes. Do these in order.**

1. **Upgrade warden everywhere first: developer machines, CI jobs, and
   the warden that build machines run.**
2. **Re-pin your hooks in every clone: `warden hooks repin v0.54.0`.**
3. **Read the security advisory** to see whether a commit was published
   without a branch, and how to remove it.
4. **Scripts that run `warden run pre-push` without a terminal** now get
   exit 4 and publish nothing. Add `--attest-only` or `--publish`, or
   `--local` when only the check matters.
5. **A hook of another tool that runs warden must pass on git's list of
   refs.** In Lefthook, set `use_stdin: true` for the job. Otherwise the
   push stops with exit 4.
6. **If you set up an AI step but do not list `steps.pre_push`,** list it.
   warden prints a notice.
7. **Only then use `--keep-existing`, or set `history:`** in a machine's
   `config.yaml`. An older warden stops at such a hook, and ignores such a
   file with everything in it.
8. **If you use `pre_push_prefix`,** list the exit status your queue gives a
   cancelled job in `pre_push_prefix_cancel_exits`. Without it, warden takes
   the cancellation for a broken queue and runs the gate at once.

Also expect:

- **After a rebase, push with `git push --force-with-lease`.** `git push`
  alone now stops with exit 4 and says so.
- **A push of nothing stops with exit 4** while a commit that is not
  pushed is checked out.
- **On Windows a dry run is not recognised yet.** Use
  `git push --dry-run --no-verify` there.
- **On Windows a gate does not notice that its `git push` is gone.** To stop
  a push, end its `warden run pre-push` process too.

### Security

- A pre-push gate started by hand published its commit, and could push the
  branch (0.6.0 to 0.53.0). It now publishes nothing.
- `git push --dry-run` did the same. It now publishes nothing on Linux and
  macOS.
- `git push` without a force option replaced a remote branch after a rebase
  (0.19.0 to 0.53.0), against the documentation. It now stops. Commits by
  other people were already protected.
- A gate went on when its `git push` had been killed or withdrawn, and
  published the commit once its checks passed (0.6.0 to 0.53.0). It now stops
  with its `git push`, on Linux and macOS.

  The security advisory of this release says how to check what a remote
  holds.

### Added

- **`warden import` takes over prek and Lefthook 2** (#558). The tool runs its
  own configuration, as one step per Git hook, next to `lint` and `test`. The
  step fails when every hook was skipped, and names them with the reason.
  `import` names every hook it leaves out, and why. See
  [the hook bridge](docs/hook-ecosystem-bridge.md#pre-commit-prek-and-lefthook).

- **Warden can run next to a hook that is already there, such as the one of
  Git LFS** (#559, ADR 0021). `warden init --keep-existing`, or `warden hooks
  enable <hook> --keep-existing`, keeps the old hook as
  `<hook>.before-warden`. At pre-commit it runs before warden, at pre-push
  after the gate and before the push, also when warden pushes itself. A
  failure of either stops the commit or push. `warden hooks disable <hook>`
  puts the old file back unchanged. Without the flag warden refuses, as
  before, and now names it.

  **Upgrade note.** Upgrade every warden on the machine before you use the
  flag. An older one stops at such a hook, and its `hooks repin` would write
  the hook without the kept one; `warden status` says so.

- **A local history of gate runs, and `warden report`** (#562, ADR 0022).
  warden keeps one line per run in the clone's git directory: times, results
  and step names, nothing a step printed. It never leaves the machine. The
  report shows the time per step, the waiting, repeated runs and the most
  frequent failures. `warden clean` removes the history.

  **It is on by default.** `history: false` in your own `config.yaml` switches
  it off. Update every warden on the machine before you set the key: an older
  one ignores the whole file then, and runs the gate without your
  `pre_push_prefix`.

- **A notice for an imported `security-scan` that scans nothing at a push.**
  Until 0.53.0 `warden import` wrote one from a `gitleaks` or `trufflehog`
  hook. That command looks only at staged or new files. The notice prints the
  line to put in its place, and changes no result.

- **The format of a published note is documented, and a note can be checked
  without warden** (#560). `docs/note-format.md` names every field, the bytes
  the signature covers and the rule for new fields.
  `scripts/verify-note.sh <commit> <fingerprint>` checks a note with `git`,
  `jq`, `openssl` and, for SSH signatures, `ssh-keygen`. It refuses what does
  not hold, and says "not judged" for a claim only warden can check
  (re-attested, external or partial). CI runs it without warden installed.

### Changed

- **A pre-push gate you start by hand publishes nothing** (ADR 0016 §1.4).
  `warden run pre-push` checks the commit and keeps its note in the clone; the
  next `git push` reuses the pass and publishes it. `--publish` publishes the
  note and the commit at once, but never a branch. `--attest-only` is
  unchanged, and so is the gate of a `git push`.

  **Upgrade note.** A script that starts `warden run pre-push` without a
  terminal now gets exit 4 instead of a publication. Give it `--attest-only`
  or `--publish` to publish, or `--local` when only the check matters.

  A hook of another tool that runs warden must pass on git's list of refs: in
  Lefthook set `use_stdin: true` for the job. Without the list warden cannot
  tell what git pushes. It now stops such a push with exit 4 and says why,
  unless the current commit is already on a branch of `origin`. A push of
  nothing stops as well while a commit that is not pushed is checked out.

  **Upgrade note.** After a rebase, `git push` alone no longer replaces the
  remote branch: git names such a branch to the hook only when you force the
  push. warden stops with exit 4 and names `git push --force-with-lease`.

- **`git push --dry-run` publishes nothing** (ADR 0016 §1.5). The gate runs and
  its pass is kept for the real push. warden recognises a dry run on Linux and
  macOS; on Windows use `git push --dry-run --no-verify`.

- **Publishing a note sends the anchor of its own commit only,** no longer
  every anchor in the clone.

- **`warden import` writes other steps for pre-commit and Lefthook** (#558).
  Only a new import changes; an existing `.warden.yaml` stays as it is.
  - The hooks of pre-commit become their own step, `pre-commit-hooks`, and no
    longer `lint`. A Makefile target or package script no longer hides them.
    Hooks of the pre-push stage now run too, as `pre-push-hooks`.
  - Lefthook commands named `lint`, `test` or `security` are no longer copied
    one by one.
  - `lint` and `test` are left out when nothing names their command. Until now
    they were listed and passed as "skipped". `import` prints the line to add;
    the profiles `standard` and `strict` need them.
  - `gitleaks` and `trufflehog` hooks no longer become `security-scan`: they
    look at staged files only. They still run with the other hooks.

- **The default push gate no longer asks an AI** (#561). Without
  `steps.pre_push`, a push now runs `rebase, test, lint, credentials`;
  `intent`, `review` and `document` are out of the default. The default
  gate is faster and gives the same answer for the same change.

  **Upgrade note.** A project that lists `steps.pre_push` keeps exactly
  what it lists. A project that does not list it, and has no command or
  agent for these steps, loses nothing that ran: they were reported as
  "skipped, no agent configured". Only a project that set one up (a
  `commands.review`, a rule's `agent:`, or a profile with `agent: claude`
  or `codex`) without listing `steps.pre_push` stops running it, and
  warden says so on stderr at each command until `steps.pre_push` is set.
  To keep the old gate, set:

  ```yaml
  steps:
    pre_push: [intent, rebase, review, document, test, lint, credentials]
  ```

  A rule with `insert_after: intent`, `review` or `document` and no such
  list now adds its step at the end. No profile's required steps change.

- Releases are prepared with relicta: the version plan, notes drawn from
  the commits, and the approval record. It never tags, pushes or
  publishes, and writes no tracked file; the owner's yes comes before the
  signed tag. `CHANGELOG.md` stays hand-written, and the tag and
  `release.yml` are unchanged. The steps and who does each are in
  `docs/releasing.md`; a policy test keeps relicta's tag, push, publish
  and changelog settings off.

- **The licence is now Apache-2.0 instead of MIT.** You may still use, change and
  sell it freely; new are an explicit patent grant and that changed files must
  say so. Releases published under MIT keep that licence.

### Fixed

- `warden status` no longer says "unsigned" for a repository without
  `trusted_keys` when this machine signs its notes; `verify` said
  "signed by <fingerprint>" for the same note (#554). The provenance line
  now states two facts: whether this machine signs ("signed by
  <fingerprint>", or "unsigned — no signing key, …") and whether a roster
  is enforced ("no trusted roster, so any signer is accepted", or
  "enforcing a roster of N key(s)"). With a roster and no signing key it
  no longer says "signed"; it says that verify refuses this machine's
  unsigned notes. A script that matched `provenance: unsigned` or
  `provenance: signed —` must change.

## [0.53.0] - 2026-12-25

v0.53.0 names a timeout. A step warden stopped because its own budget ran
out now reads `timed_out` in the timings instead of `fail` (ADR 0019). It
still fails the gate and writes no note: only the name of the outcome
changes. A runner that records timings can now tell a machine that is too
slow from a broken change. The pre-push prefix can now name the exit
statuses that mean its queue cancelled the wait, so a cancelled wait runs
no gate instead of running one outside the queue. `verify --against
origin/main` names the steps a note did not run that the target branch's
policy runs for the same change (ADR 0020), so a required step dropped on
a branch no longer passes unnoticed. `verify` no longer blames a developer
for a missing note it cannot explain. A new example shows fast, required
and optional lanes built from today's settings, including the gaps that
remain.

**Upgrade notes. Do these in order.**

1. **Upgrade warden everywhere first: developer machines, CI jobs, and
   the warden that build machines run.** An older warden refuses a
   `config.yaml` that names `pre_push_prefix_cancel_exits`, and then runs
   its gates without the prefix.
2. **Re-pin your hooks in every clone: `warden hooks repin v0.53.0`.**
3. **Readers of warden's timings must know `timed_out`.** It is a new
   value of an existing field. Wardens from 0.49.0 keep it, and the
   note's timings signature still verifies. kiln reads it from 0.15.0;
   kiln releases before 0.15.0 do not read warden's timings at all.
   Another tool that maps the status to a fixed set should add the word.
4. **Only then set `pre_push_prefix_cancel_exits`** (for example `[9]`
   with a netrun queue) in each machine's `config.yaml`.

Also expect:

- **No repository has to change anything.** The new setting is per
  machine and opt-in, `timed_out` is output, and `--against` is a report
  unless asked to fail.
- **`--require-reference-steps` on one commit needs a pinned `--key`**,
  like `--min-profile`: it is a gate, and the roster in the checkout under
  test cannot vouch for that checkout. `verify --range` reads its roster
  from BASE and needs no `--key`.
- **A validated note's `verify` output has a new line**: "no base policy
  to compare" without `--against`, or the reference and its comparison
  with it. The verdict line and the exit code are unchanged; a script
  that reads the whole output should allow for it, or use `--json`.
- **A step that timed out says so in its summary line**, as before. An
  agent step stopped by its budget now reads "review timed out after N"
  instead of "context deadline exceeded".
- **A missing note reads "no warden note: no gate recorded this commit
  (…)"** instead of naming a bypass. A script matching the old text
  must change.

### Changed

- A step warden stopped because its `timeouts:` budget ran out reads
  `timed_out` in the timings instead of `fail`: in the printed table, in
  `--timings-json` and in a note's timings (ADR 0019, #545). It is still a
  failure: the gate fails and writes no note, exactly as before; only the
  name of the outcome changes. A tool's own time limit (go test's ten
  minutes) is a plain non-zero exit to warden and stays `fail`. This holds
  for agent steps too: an agent stopped by its budget now says "review
  timed out after N" instead of "review agent (…) failed: context deadline
  exceeded", while an agent that fails by itself stays a plain failure. This
  includes a per-workspace or batch step, and a step whose budget ran out
  while it waited for another process's lock or for a workspace slot. A runner
  that records timings can now count timeouts per step and tell a machine
  that is too slow from a broken change.

  **Upgrade notes.** `timed_out` is a new value of an existing field: no
  configuration key, no new field, and the note's signed payload is
  unchanged. Wardens from 0.49.0 keep the word when they read a note, and
  its timings signature still verifies. kiln releases before 0.15.0 do not
  read warden's timings at all; a kiln built from main between kiln#192
  and kiln#358 drops the whole timings document on a status it does not
  know; from 0.15.0 kiln records `timed_out`. This change is released only
  after kiln v0.15.0 is on the boxes.

### Added

- `warden verify --against TARGET` names the steps a note did not run
  that the policy at the tip of the target branch runs for the same change
  (ADR 0020, #545): "steps the target policy runs that this note did not:
  unit", with the reference it used ("reference: origin/main at …") and,
  in `--json`, `reference`, `steps_missing_from_reference` and
  `steps_not_in_reference`. `verify --range BASE..HEAD` does the same for
  every commit with BASE as the reference. The reference's own rules are
  matched against the change, and nothing in the note or the branch
  chooses it, so a step dropped in an earlier push of the same branch, or
  a branch forked before the target added a step, is still named. Where
  the note records step outcomes, a step it lists but skipped counts as
  missing when the target has a command or agent for it ("listed but
  skipped"); a note without outcomes is compared by name, and verify says
  so. Nothing fails unless the caller passes `--require-reference-steps`,
  which on one commit is a gate like `--min-profile` and needs a pinned
  `--key`:
  a comparison that cannot be made (no merge base, a reference config
  that does not load) reads "no comparison: …" and fails only with the
  flag (reason `reference-unavailable`), and on the target tip itself
  nothing is compared. Without a
  target, a validated note now reads "no base policy to compare", so the
  silence is never read as "ran everything the target requires". Not
  detected: a step whose command does nothing (`unit: "true"`) and an
  advisory step that failed.

- `examples/lanes/run.sh` and a README section, "Fast, required and
  optional lanes": a fast pre-commit lane, a required pre-push lane and
  advisory steps, built only from existing settings, in a throwaway
  repository with its own key. It shows what a reader of the result gets
  for a fresh pass and for stale, missing, timed-out, skipped,
  wrong-candidate and changed-policy runs. The gaps that exist today are
  shown, not hidden: a dropped required step passes plain `verify` and is
  named only with `--against`, a skipped one passes plain `verify` without
  a profile, and a tool's own time limit reads `fail`. The golden-fleet scenario
  `TestGoldenFleet_LanesShowEachStateAsItIsToday` runs the same scenes
  (#545).

### Fixed

- `warden verify` and `verify --range` no longer name a developer bypass
  as the cause of a missing note. A commit without a note now reads "no
  warden note: no gate recorded this commit (a push with --no-verify, a
  commit made outside warden, or one the forge made, such as an
  update-branch merge)". The note's absence is what warden observed;
  the old text claimed a cause it had not, which was wrong for a merge
  commit the forge made (#545).

- A queue wait cancelled from the queue's side no longer runs the gate
  outside the queue (#546). A new user setting,
  `pre_push_prefix_cancel_exits` (in `config.yaml`, beside
  `pre_push_prefix`), names the prefix's exit statuses that mean
  "cancelled". When the prefix ends with one before it let its command
  run, no step starts, no note is written and the push fails with "gate
  prefix cancelled (exit N); no gate ran, push again to requeue". Every
  other prefix failure, and every exit after the gate was admitted, keeps
  #542's behavior: the gate runs, and its result is its own. Unset,
  nothing changes. In a repository's `.warden.yaml` the key is ignored
  with one notice. An older warden refuses a `config.yaml` that names the
  key and runs its gates without the prefix, so upgrade first.

## [0.52.0] - 2026-12-24

v0.52.0 lets a machine put its pre-push gates in a queue. A new user
setting, `pre_push_prefix`, names a program that runs its arguments as a
command once a slot is free, such as a load gate or a job queue. The
pre-push gate's steps wait behind it. warden knows nothing about the
program, the program never runs the gate, and whatever it does, the gate
runs and its result is its own (#542).

**Upgrade notes.**

1. **Nothing changes unless you write the setting.** Without
   `config.yaml` in warden's user config directory, a run is the same as
   under 0.51.0. No repository, CI job or Kiln box has to change anything.
2. **Upgrade, then re-pin your hooks in every clone:
   `warden hooks repin v0.52.0`.** A hook pinned to an older release keeps
   running that release when no `warden` is on `PATH`, and an older
   warden does not read the setting.
3. **The setting is yours, never a repository's.** Put it only in
   `config.yaml` in warden's user config directory (on macOS
   `~/Library/Application Support/warden/`). A `.warden.yaml` that names
   `pre_push_prefix:` loads under 0.52.0, with the key ignored and one
   notice, but an older warden refuses it as an unknown key and so blocks
   every commit there. Keep it out of repositories.

Also expect, once the setting is made:

- **Only the pre-push gate's steps wait.** Not pre-commit, not
  `--attest-only` (so never on Kiln boxes or in CI), not a gate reused
  after a failed push, and not a warden started inside a gate's step.
- **One more process during a gate:** `warden hold --ready FILE`, started
  by the program, holds the slot until the steps are over.
- **New lines:** `warden: queued 4m12s for the gate prefix (not part of
  validation)` before the step timings, and one line when the program fails
  (`gate prefix failed (exit N), running the gate without it`) or ends during
  the gate. `--timings-json` gains `queued_ms`, only when there was a wait.
  Nothing new is written into a note.
- **A long wait can cost git's connection.** git connects before the
  pre-push hook, and a remote may close a connection that stays idle. The
  gate still passes and its note is published, but git reports `fatal: the
  remote end hung up unexpectedly`. Push again: the same push reuses the
  passed gate and does not wait again. Over SSH, `ServerAliveInterval 60`
  for the remote's host keeps the connection open.

**Going back to 0.51.0.** Reinstall 0.51.0 and run
`warden hooks repin v0.51.0`. 0.51.0 does not read `config.yaml`, so the
setting simply has no effect there; delete it if you like. Notes written by
0.52.0 keep verifying under 0.51.0: their format did not change.

### Added

- **A user-level command prefix for the pre-push gate's steps (#542).**
  `pre_push_prefix: [program, args…, --]` in `config.yaml` in warden's user
  config directory puts the steps behind any program that runs its arguments
  as a command, such as a queue or a load gate. The program runs `warden hold
  --ready FILE`, never the gate: warden runs the steps once FILE appears, and
  lets the program go when they are over. Whatever the program does, the gate
  runs and its result is its own: a failure is one line, and the gate runs
  without it. Not for pre-commit, `--attest-only`, or a warden started inside
  a gate's step. A `.warden.yaml` that sets the key still loads; the key is
  ignored with one notice. The wait is shown as its own line and as
  `queued_ms` in `--timings-json`, never in a note. Unset, nothing changes.

### Documentation

- **ADR 0018: hybrid post-quantum signatures, accepted as "not now" (#481).**
  Notes and attestations keep Ed25519 signatures. The ADR names the triggers
  that reopen the decision, 2027-06-30 at the latest, and sketches the design
  for when one fires. Nothing in warden changes.

## [0.51.0] - 2026-12-23

v0.51.0 lets a repository run any reviewer before a push without letting it
stop the push, and makes a failed gate easier to read. `commands.review`
runs the command the configuration names, and `advisory: [step]` shows a
step's result without letting it decide (ADR 0017). A failed step now says
how it ended (its exit status or signal) and where its whole output is. An
agent step that ran no longer reads as "passed". A step that writes beside
another in a parallel batch is named. Pushing again after git's own push
failed reuses the passed gate instead of running it again (ADR 0016).

**Upgrade notes. Do these in order.**

1. **Upgrade warden everywhere first: developer machines, CI jobs, and the
   warden Kiln runs.** An older warden refuses a configuration that uses
   `advisory:`, and so blocks every commit in that repository.
2. **Re-pin your hooks in every clone: `warden hooks repin v0.51.0`.** A
   hook pinned to an older release keeps running that release when no
   `warden` is on `PATH`.
3. **Kiln must learn the word `advisory` before any repository adopts
   `advisory:`.** warden writes it as a step's status and outcome in the
   timings document, and Kiln today drops a timings document with a word it
   does not know. Nothing breaks: the run's result is unchanged, only its
   step timings are not recorded. Until then, leave `advisory:` out of
   repositories that Kiln gates.
4. **Only then let repositories use `commands.review` and `advisory:`.**
   Under the `standard` and `strict` profiles, `review`, `intent` and
   `document` stay agent steps: give a review command another step name.

Also expect:

- **No repository has to change anything.** Every new behaviour is either
  opt-in (`commands.review`, `advisory:`) or output.
- **An agent step that ran reads "ran, no verdict read"** for `intent`,
  `review` and `document`, on every text surface: the run's lines, the
  commit status, the PR comment, the live and attached views, and the
  MCP and JSON progress summaries. No existing JSON value and nothing
  signed changes: `step_outcomes` still says `executed`. A script that
  matched "(claude) passed:" in a step summary must match the new text.
- **A failed step's message names how it ended,** for example
  `step test failed (exit 1)` or `step linux-test failed (killed by
  SIGKILL)`. A script that matched the whole line `step X failed` must
  allow the clause.
- **Failed steps' full output stays on disk** under
  `.git/warden/step-logs/`, for local runs only (never under
  `--attest-only`, so not on Kiln boxes or in CI), owner-only, newest 20
  runs, and **not redacted**. `warden clean` removes it, and exits 75 when
  a gate is running.
- **The local attach protocol gains one text field, `step_label`.** An
  older `warden attach` ignores it; a newer one attached to an older run
  falls back to the outcome fields.
- **A parallel-write warning** appears when steps sharing one worktree in
  a parallel batch change it. It never fails a run that passed before. A
  tracked change still there when the push is attested is refused as
  before, now naming the batch and the files. Fix it with `writes:` or
  `parallel: false`.
- **A pass is remembered for an hour** under `.git/warden/gate-passes/`, so
  a second `git push` after a failed push reuses it. It is local, signed
  with this machine's key, and never published.

**Going back to 0.50.0.** Remove `advisory:` and any `commands.review`,
`commands.intent` and `commands.document` from `.warden.yaml` first:
0.50.0 refuses `advisory:`, and it ignores those commands and runs the
agent. Then reinstall 0.50.0 and run `warden hooks repin v0.50.0`. Notes
written by 0.51.0 keep verifying under 0.50.0: their format did not change,
and an advisory step counts towards a required step under neither.
`.git/warden/step-logs/` and `.git/warden/gate-passes/` are ignored by
0.50.0, and can be deleted by hand.

### Added

- **A command for the review step, and advisory steps (ADR 0017, #524).**
  `commands.review` (and `commands.intent`, `commands.document`) now runs
  that command instead of the agent: an ordinary command step. Before, it
  was silently ignored. `advisory: [step, …]` names command steps whose
  result is shown and never stops the push: a failing exit, a time-out or
  a missing program is printed as "review: exit 1, advisory" with the
  command's output (for exit 0 too), and the gate goes on. An advisory step is never
  reported as passed: the status, the pull-request comment, the timings and
  `feedback status` say advisory; the note records `review.advisory` and
  nothing of its output; it records no execution contract, so it never
  satisfies a required step. `advisory:` is refused for `credentials`, for
  `rebase` and for a step the profile requires, and a command for an agent step is
  refused under a profile that governs agent steps. Release first, config
  second: an older warden refuses the `advisory` key.

- **Pushing again after a failed push reuses the passed gate (ADR 0016,
  #526).** When the gate passed and git's own push then failed (a long gate
  that outlived the SSH connection), `git push` again no longer runs the
  gate. It reuses this machine's pass when it is exactly the same push: the
  same commit, tree, branch, remote and push URLs, the same remote branch
  value, the same resolved policy and warden binary, within an hour. The commit's note must
  still be the gate's own full-scope note, signed by this machine's key.
  No step runs and no note is written; the notes and the status are
  published again, and git completes the push. The run says `reused, no
  steps run` and names the note, and the JSON summary carries
  `reused_gate`. Anything else runs the gate. The pass is a signed local
  record under `.git/warden/gate-passes/`, signed with this machine's own
  key, never published or read by `verify`. An approval given for the
  first push counts for its retry.

### Fixed

- An agent step that ran and exited 0 no longer reads as "passed". The run's
  output, the commit status, the PR comment, the live and attached views and
  the step summaries say "ran, no verdict read" for `intent`, `review` and
  `document` alike, since warden reads no verdict from an agent (#532). No
  existing JSON value and nothing signed changes: `step_outcomes` and the
  signed record still say `executed`, and a required `review` under `strict`
  is still satisfied by an agent that ran. The step summary text (also in
  MCP's progress) changes, and the local attach protocol gains one text
  field, `step_label`.

- **A failed step says how it ended and keeps its output (#531).** The
  verdict names the signal that killed the command, or its exit status with
  what a shell means by a reserved one ("exit 137: what a shell reports for a
  process killed by SIGKILL, often out of memory"), and how long it printed
  nothing before it ended. The complete output is kept in an owner-only file
  under `.git/warden/step-logs/` (newest 20 runs) for a local run, never
  under `--attest-only`, and its path is printed; `warden clean` removes the
  logs. No log content goes into a note, a status or a comment, and none is
  redacted. The run's directory is made fresh before the first step, with no
  symbolic link on the way, and written only through a handle on it; no
  existing file is opened, and a passing run leaves nothing. `warden clean`
  leaves the logs while a gate runs, and a log that cannot be kept is said as
  a warning. A killed container no longer reads like a failing test.

- **A step that writes in a parallel batch is named (#535).** Steps not under
  `writes:` share one worktree in a parallel batch, so a command that writes
  there anyway (a fixing lint, a generator) raced its siblings, and the result
  could depend on load. warden now checks the shared worktree before and after
  such a batch: any change gives a warning every run with the steps, the
  files (or that HEAD moved, when a step committed) and the fix (`writes:` or
  `parallel: false`), and nothing that passed before fails because of it; a
  tracked change still there when the push is attested is refused as before,
  and the refusal now names the steps and the files still dirty; a failing
  step that shared the worktree gets the same hint. File names with control
  characters or invalid UTF-8 are quoted. Files `.gitignore` covers are not checked. The
  README no longer says every parallel step has its own worktree.

- **A note is bound to the commit the gate checked.** If HEAD moved
  after the checks (a commit made in the checkout while the gate
  finished), the note was bound to the new HEAD, a commit that never ran
  the checks. warden now writes no note and stops the push.

## [0.50.0] - 2026-12-23

v0.50.0 makes the `warden/gate` commit status as careful as the note it
points at (ADR 0015). A partial monorepo check no longer posts `success`. A
status that was not posted is reported on a line a program can read, not
only in a warning. And `warden status publish` posts the status for a note
already on the remote, so a lost status no longer costs a full gate rerun.
Callers that pin signers can also pin retired keys for the commit key,
`verify --range` and `attest`, and a background watcher says what it is
doing before its first snapshot. After a pass, warden's last line says to
push again if git's push then fails, for a long gate that outlives the SSH
connection.

**Upgrade notes. Do these in order.**

1. **Upgrade warden everywhere first: developer machines, CI jobs, and the
   warden Kiln runs.** An older warden has no `status publish`, rejects
   `--retired-key` on the commit key and `attest`, and refuses a
   `warden.feedback/v2` document (`feedback status` exits 1). Workflows that
   install `latest` pick this release up as soon as it is published.
2. **Re-pin your hooks in every clone: `warden hooks repin v0.50.0`.** A
   hook pinned to an older release keeps running that release when no
   `warden` is on `PATH`, so it neither posts `pending` for a partial gate
   nor reports a missing status.
3. **Only then let callers use the new flags:** Kiln's `status publish`
   (kiln#200), and `--retired-key` on the commit key.

Also expect:

- **Partial gates post `pending`, not `success`** (see Changed). This needs
  both `status.enabled: true` and `workspaces.select: affected`. On
  2026-12-23, a read-only code search across the fleet found 22
  repositories whose `.warden.yaml` has `status:`, and none with
  `select: affected`. So no fleet repository changes on publish day; one
  that turns on affected mode later will see pull requests wait for a full
  run. Code search can miss a file, so check a repository you know uses
  affected mode.
- With `status.enabled`, a passing run whose status was not posted prints
  `warden: status=not-published reason=<reason>`, and a machine without
  `gh` now warns where it used to be silent. Exit codes do not change.

### Added

- **After a pass, warden says to push again if the push itself fails
  (#526).** git opens its connection before the pre-push hook runs, so a
  long gate can outlive it: the gate passes and then git's push fails, and
  nothing said that only the transport failed. A pass that git completes
  now ends with `warden: gate passed for <sha>; git pushes it now. If that
  push fails (a dropped SSH connection, for example), run git push again.`
  The README has a new section on long gates and SSH (keepalives,
  multiplexing, running the gate before pushing).

- **A missing `warden/gate` status is reported, not hidden (ADR 0015 §1,
  #517).** With `status.enabled`, a passing run whose commit status was not
  posted now prints `warden: status=not-published reason=<reason>` beside
  the warning, and the MCP and axi run summaries carry `status` (`state`,
  and `reason` when not published). The reason is one of
  `note-not-published`, `forge-unavailable`, `anchor-push-failed` and
  `post-failed`, never the forge's own output. The exit code does not
  change. Nothing is printed when status publishing is off or for a named
  commit, and a partial gate's `pending` is reported as posted. A machine
  without `gh` now also gets the "commit status was NOT published"
  warning; before, it was silent.

- **`warden status publish` posts `warden/gate` for a note already on the
  remote (ADR 0015 §2, #517).** When the note was published and the status
  was not, the status no longer needs a full gate rerun. The command posts
  `success` only for a full-scope note signed by a key the caller pins
  (`--key`, or `--retired-key` within its bound, with `--min-profile` applied
  as `verify` applies it). It reads that note from the remote itself, through
  a private ref unique to the run and deleted on every way out, and posts to
  the repository the remote's URL names. It refuses affected-scope,
  external, re-attested and merge-result notes. `status:` is read from the
  remote default branch's current tip (or `--trusted-anchor`), never from
  the commit. It writes nothing to the remote. After posting it reads the
  note again and posts `error` over the success if the note changed or
  cannot be read again; an interruption after the post has started does
  not stop that, and a post cut off before the forge answered is reported
  as unknown, not refused. Every network call has a time limit, and a
  token in the remote's URL is never printed. Exit 0 posted, 1 refused or
  not confirmed, 2 bad invocation.

- **A watcher says what it is doing before its first snapshot (#508).**
  `warden watch --staged` (and live container watching) held the worktree's
  lock but wrote no feedback document until it had checked a snapshot. A
  watcher that could not read the worktree (a corrupt index, a configuration
  that does not parse) kept running, said so once on stderr, and
  `feedback status` reported no background feedback at all. The watcher now
  writes its document as soon as it holds the lock: `starting`, then
  `blocked` with the reason when the worktree or its snapshot cannot be
  read, refreshed on every heartbeat. The reader reports such a document as
  `no_snapshot` and judges it without computing a snapshot itself, so the
  watcher's reason is what you see. Diagnostics are withheld, as for any
  document that does not describe the worktree.
  - This document is `warden.feedback/v2`, written only while there is no
    snapshot; every document with a snapshot is `warden.feedback/v1`,
    unchanged. warden 0.49.0 and earlier read every v1 document as before
    and refuse a v2 one by its schema (`feedback status` exits 1), where
    they used to say there was no feedback. See
    [before the first snapshot](docs/background-feedback.md#before-the-first-snapshot).

- **`--retired-key` for the commit key, `verify --range` and `attest`
  (#503).** A caller that pins its signers could pass a retired key only to
  the `tree` and `equivalent` proof keys (#501). With a pinned `--key`, the
  commit key and `attest` refused every note the retired key signed, so the
  same note read as proven to one and untrusted to the other. They now take
  `--retired-key <fingerprint>@<full commit id of last_signed>` with the
  same rules:
  - It is a pin like `--key`. With either, `.warden.yaml` is not read (for
    `verify --range`, the base's is not), also when only `--retired-key` is
    given.
  - A note the key signed is trusted only on its `last_signed` or an
    ancestor of it, with the ancestry read over hash-verified objects, so a
    graft or replace ref cannot widen the bound.
  - A retired key that signed nothing here vouches for nothing on its own.
  - `verify --json` reports the pinned keys in `retired_keys`.
  - **Kiln:** the help of `verify --retired-key` still opens with
    `with --proof-key tree or equivalent:`, so Kiln's check of which keys
    the flag serves reads it as before. A test pins that opening. Older
    wardens reject the flag on the commit key and `attest`.

### Changed

- **Behaviour change for repositories with both `status.enabled: true` and
  `workspaces.select: affected`: a partial check posts `warden/gate` as
  `pending`, not `success` (#520).** A pre-push run that checked only the
  affected workspaces used to post `success`, as a full gate does, with
  "partial check" only in the description. Branch protection reads the
  state, so a partial check satisfied a required `warden/gate`, while
  `verify`, `attest --predicate vsa` and `doctor` all refuse the same note.
  It now posts `pending`, and the run warns that the pull request will wait.
  A full-scope run of the same commit (`warden run pre-push --attest-only`,
  or CI) posts `success` over it. Full-scope runs, and every run under
  `select: all`, post `success` as before. A partial run of a commit that
  already carries a trusted full-scope note (signed by a trusted key, same
  configuration and tree) checks every workspace instead, under the new
  full-scope rule `already-full`, so the note is never downgraded and the
  status stays `success`. See `docs/monorepo.md`.

## [0.49.0] - 2026-12-22

v0.49.0 makes doctor judge who signed, not only that a note was signed, and
lets a signing key be rotated without re-gating history (ADR 0014). It also
completes proof reuse for CI callers such as Kiln: tree-scoped and
equivalent proofs, merge-result proofs, pinned note objects and caller-pinned
refs, with every object a proof rests on read hash-verified. `reattest` now
re-runs the commit-scoped steps a squash needs instead of carrying verdicts
that were never reached for it, and the pre-push gate no longer rebases or
pushes on its own.

Several verdicts change. Read the upgrade notes before upgrading, and upgrade
in their order.

**Upgrade notes. Do these in order.**

1. **Upgrade warden everywhere first: every developer machine, every CI job
   and the warden Kiln runs.** An older warden reuses nothing from a tree
   scope, refuses a rechecked note and a keyless re-attestation written by
   this release, and still accepts re-attestations that carry commit-scoped
   verdicts, which this release refuses. `provenance-main.yml` and any workflow that
   installs `latest` pick this release up as soon as it is published, so
   their verdicts change at once (see Changed).
2. **Re-pin your hooks in every clone: `warden hooks repin v0.49.0` (#466).**
   A hook shim pinned to an older warden keeps running that version's binary
   when no `warden` is on `PATH`, so a hook pinned before #462 still rebases
   and pushes on its own after you upgrade. A run re-pins automatically only
   to a stamped release newer than the pin (#468).
3. **Only then add `retired_keys` to a `.warden.yaml`.** An older warden
   rejects the unknown field and blocks every commit in that repository.
   Rotate as `docs/key-rotation.md` describes: re-attest the open gaps with a
   key that stays trusted before retiring the old one, and in a squash-merge
   repository do that before every rotation. Callers that pin signers pass
   retired keys themselves with `--retired-key` (Kiln: kiln#323); the commit
   key and `attest --key` do not take it yet (#503).

Also expect:

- Under a `trusted_keys` roster, notes signed outside it now read as
  unverified, and `doctor --ci` exits 3 on them. Measured before release on
  the adopted repositories with a roster: 11 commits in 2 repositories change
  verdict.
- In a repository whose gate has commit-scoped steps, existing squash-merge
  re-attestations stop verifying. Kiln re-runs the gate on such a commit
  once; `warden run pre-push --attest-only` does the same by hand.
- The pre-push gate's `rebase` check needs git 2.38 or later and fails
  closed with an older git.
- `hooks:` in `.warden.yaml` now warns; remove it before a later minor
  release stops accepting it.

### Added

- **`retired_keys`: rotate a signing key without re-gating history (#489,
  ADR 0014 §3).** A roster entry `retired_keys: [{key, last_signed}]` keeps a
  retired key's notes verified on `last_signed` and its ancestors and refuses
  them on any later commit; deleting a key outright still refuses everything
  it signed (revocation). The bound is commit ancestry, never a timestamp.
  doctor, audit, evidence, fleet and reattest all apply it, judging each
  signer at its own commit (a re-attestation's carried original at the
  commit it attests). doctor's anchor line, `warden key list` and `status`
  show retired keys. Through `extends:`, retired keys union and
  the base's bound wins. See `docs/key-rotation.md`, including the residual
  risk of retiring rather than revoking. **Upgrade note:** release first,
  config second: an older warden refuses the new field. **Squash merges:** a
  pull request's head is never an ancestor of `last_signed`. So after a
  rotation, a squash whose only proof is the retired key's note on that head
  is no longer reattestable, and doctor reports it as unverified. Run
  `warden reattest --all --push` from a machine whose key stays trusted before
  retiring the old key.
- **`verify`, `verify --range`, `attest` and `reattest` apply `retired_keys`
  as doctor does (#497).** Each judges every signer at its own commit: a
  retired key vouches only for its `last_signed` and that commit's
  ancestors, and a re-attestation's carried original is judged at the commit
  it attests.
  - `verify --range` reads `retired_keys` from the BASE ref, like
    `trusted_keys`, never from the head it judges.
  - Single-commit `verify` and `attest` use the committed roster.
  - A pinned `--key` replaces the roster, retired keys included.
  - `reattest` leaves a note signed by a retired key alone while it is
    within the key's bound, so a sweep after a rotation, from any machine,
    rewrites only what doctor reports as broken. A roster with only
    `retired_keys` counts as a roster.
  - The `tree` and `equivalent` proof keys apply retired keys only when the
    caller pins them with `--retired-key` (#501).
- **`--retired-key` for the tree and equivalent proof keys (#501).**
  `verify --proof-key tree|equivalent` trusts only the signers its caller
  pins, never the roster, so a retired key counts there only when the caller
  pins it.
  - A repeatable flag, `--retired-key <fingerprint>@<full commit id of
    last_signed>`, pins a retired signer. A proof it signed is lent only from
    its `last_signed` or an ancestor of it, with that ancestry read over
    hash-verified objects, like the rest of a proof-key verify.
  - `--json` reports the pinned keys in `retired_keys`.
  - Trust comes only from the caller: the checkout's roster is never read
    for reuse, also when only `--retired-key` is given.
  - **Kiln and other callers:** send one `--retired-key` per retired signer,
    from the same trusted source as `--key` (for Kiln, operator
    configuration, as `KILN_TRUSTED_KEYS` is). Send it only to a warden that
    has the flag: an older warden rejects it as unknown. The commit key
    (`verify --key` without a proof key) and `attest --key` do not take it
    yet (#503).
- **Reports name the trust anchor (#489, ADR 0014 §7).**
  - `audit --format json`, `axi` and MCP's audit output gain `trust_anchor` (`roster`, `pins` or `none`), `anchor_keys` and `retired_keys` per report; audit JSON also gains `anchor_at`.
  - `fleet` reports `trust_anchor` per repository and counts adopted repositories without one in `no_anchor`, naming them in its text output.
  - A repository without an anchor is flagged, never failed: having no roster is an opt-out, and fleet's exit code stays tied to bypasses.
  - The `untrusted` column ("gated, but no signer the trust anchor names proves it") counts notes signed outside the roster as well as spans whose note fails.
- **`warden reattest --runner ID` re-runs the commit-scoped steps (#435,
  ADR 0013).** When a squash reproduces a gated PR head whose gate had
  commit-scoped steps (a message lint, `credentials`, a delta scan, an agent
  review), reattest re-runs exactly those steps on the squash, measured from
  its trusted base, and writes a note only if they pass. It refuses, writes
  nothing and names every reason when the head's run has no matching tree
  scope, the squash's own change requires a step the head never checked, a
  re-run fails, or no key can sign. Verify, `verify --range`, doctor, audit,
  evidence, MCP and axi recompute and judge such a note, reporting a refusal
  as `recheck-refused`. An older warden refuses a rechecked note, so upgrade
  verifiers before relying on one.
- **Tree-scoped proofs (#431).** A caller can now reuse a proof for a new
  commit with an identical tree, such as an up-to-date merge.
  `warden run pre-push --proof-key tree [--runner ID]` adds a signed
  `tree_scope` beside the note. It records the tree and a fingerprint of the
  resolved policy, the warden version, the step commands' executables, the
  platform, the runner identity and, as a digest, the operator's
  configuration outside the tree (git config at the system, global and
  command scopes, and the `WARDEN_*` overrides; scope version 2, ADR 0013
  §2).
  `warden verify --proof-key tree --branch B --key K` accepts that proof for
  the new commit, and names the proven commit (`proven_commit`), only when the
  tree and the whole fingerprint match, the signer is pinned, the proof is a
  local full-scope run, and no step is commit-scoped. Otherwise it lists every
  reason the proof was refused. `--runner` is required on both sides.
  Commit-scoped detection fails closed. Scripts, `make`/`just` targets,
  package-manager scripts, interpreters and history-reading git (`git -C . log`
  included) are commit-scoped. A new `tree_safe:` key lets a repo assert that
  an opaque step reads only the tree. The tool probe reads past `exec`, `if`,
  `env`, `timeout`, `nice`, `xargs` and similar to record the real
  executable. The scope sits outside the signed payload, so
  older verifiers read the note as a plain proof of its own commit and reuse
  nothing from it. (Version 1 scopes, written only by development builds of
  this cycle, still lend plain tree proofs.) Default
  behaviour is unchanged: nothing is recorded or reused without the flags, and
  `.warden.yaml` cannot turn the mode on. The new `commit_scoped:` and
  `tree_safe:` keys are rejected by older wardens, so release first (ADR 0010).
- **Merge-result proofs (#446).** `warden run pre-push --merge-result
  <remote>/<base>` builds the commit a forge's update-branch would make from
  HEAD and the fetched base (parents `[HEAD, base]`, git's merge tree), gates
  it attest-only in its own worktree, and publishes its note and the commit as
  `refs/warden/merge/<sha>`. HEAD is not gated or pushed again; a conflict
  attests nothing. The base must be on the gate's remote, and the worktree
  exposes none of the checkout's installed dependencies. `warden verify
  --proof-key equivalent --key K` then accepts that proof for the forge's
  merge when the two share their tree and ordered parents (read ignoring
  replace refs), the base parent is on the default branch's first-parent
  line, the record is a local full-scope run by a pinned key with no
  dependency drift, and no step that ran is commit-scoped: declared
  `commit_scoped:`, or with a command that visibly reads the commit (`git
  rev-parse HEAD`, `git log -1`), by the commit or its base. It names
  `proven_commit`, lists refused candidates, and takes `--exclude`. No record
  field changes. Kiln is one consumer (kiln ADR 0016); the threat model is in
  ADR 0012.
- **Pinned note objects for lent proofs (kiln#239).** `warden verify
  --proof-key tree|equivalent --note-object <oid>` judges exactly that note
  object, read from the object store ignoring replace refs, instead of what
  `refs/notes/warden` names. No notes ref is read or fetched, and the commit's
  own note does not answer. The only candidate is the commit the record names,
  which must be another commit with the same tree. The object must be a full
  object id naming a blob that holds a run record; anything else is an error.
  The record's commit must be a full lowercase object id naming a commit, a
  signature on the commit's own note that does not verify still refuses, and
  every object read a proof rests on now ignores grafts as well as replace
  refs. `--json` names it as `proven_note`: the object judged, not one any
  ref or remote holds. A caller that reads the ref before and
  after the verify can then rely on warden's tree-scope checks (fingerprint,
  runner, commit-scoped steps) having been made on the object it lends.
- **`verify --proof-key tree --exclude` (kiln#216).** A caller can rule out
  tree-identical candidates warden would otherwise lend first, for reasons
  warden cannot see, such as a note that never reached the remote. Each
  excluded commit is reported in `tree_refusals` as `excluded by the caller`,
  and the next candidate is tried. Exclusion only narrows reuse, and it
  never affects the commit's own note. A commit that does not resolve fails
  the verify.
- **An unpinned reuse verify names the note object it judged (#442).** A
  tree or equivalent verify that lends a proof read from
  `refs/notes/warden` reports that note's blob id as `proven_note`, with
  `proven_note_hash_verified: true` (the read has been hash-verified since
  #457), so a caller can lend exactly the object the verify judged instead
  of reading the ref again. The human output says where the note was read
  from.
- **`tree_safe:` counts only as the trusted base declares it (#440).** A
  change cannot vouch for its own history-reading script. Verify,
  `verify --range`, doctor, `reattest` and the run's own "not reusable"
  notice judge `tree_safe:` declarations against trusted bases, as
  `trusted_keys` and the forge policy are:
  - every commit at stake has a base: C, and the commit whose proof C would
    use. The base is where the commit's history meets the anchor's
    first-parent line, or, for a commit on that line, its first parent. A
    commit merged in through a second parent is not on the line. A step is
    tree-safe only if the commit and every base declare it, for the same
    command. So a series cannot vouch for itself, whether it lands by
    squash, rebase-merge or merge commit.
  - the anchor is the gate's own BASE for `verify --range`, and the remote's
    default branch (`origin/HEAD`, `main` or `master`) otherwise, never the
    branch under test. A default branch with another name needs
    `git remote set-head origin <branch>`. A range gate is only as
    trustworthy as its BASE: meaningful when BASE is a protected branch,
    not on a feature-branch push, whose BASE is the author's previous push.
  - `commit_scoped:` from the commit or any base counts.
  - with no trusted base (no default branch ref here, an orphan history, a
    root commit), no `tree_safe:` is honoured, and the refusal says why. A
    base whose config cannot be read, or a git failure while finding it,
    allows no reuse.
  - verify, `verify --range`, doctor and `reattest` name, beside each step
    not re-checked, why a `tree_safe:` declaration for it was not honoured
    (`not_rechecked_why` per commit in `verify --range --json`; `verify
    --json` carries it in the `failures` text).

  (ADR 0010 §5, ADR 0011 §3.) A pull request that adds or widens a
  declaration gets no reuse until it merges. **Accepted limit:** a change
  that edits a script the base already declares `tree_safe:` keeps reuse:
  the declaration is about the step's command, not the script's contents.
  Keep such scripts reviewed.

- **Reuse verifies take the refs they rest on from the caller (#460).**
  `verify --proof-key tree|equivalent --trusted-anchor <commit>` judges reuse
  declarations against that commit instead of `<remote>/HEAD|main|master`,
  and `--proof-key tree --push-base <commit>` measures the push diff from it
  instead of the remote branch refs, which warden reads as the repository
  has them and cannot verify. A pin must be a full object id naming a
  commit, read hash-verified, and a push base must be an ancestor of the
  commit; a pin warden cannot honor refuses rather than falling back to the
  ref. `--json` reports `trusted_anchor` and `push_base` with their `source`
  (`caller`, the ref read, or `empty tree`), so an unpinned answer says it
  rested on a ref.

- **A lent proof's history is read hash-verified, in one view per verify
  (#456, #459).** Every walk a tree or equivalent verify makes (the merge
  base, the mainline fork, the fingerprint's diff) runs over commits, trees
  and blobs read hash-verified into one private repository for that verify,
  so git walks only verified objects. A walk that fails poisons the view for
  the rest of that verify: a later walk is refused, never answered from an
  incomplete history. On a shallow clone, whether "no merge base" is
  trustworthy is judged from the two commits' own ancestry.

- **Step timings (#432).** Every run records each step's start, finish and
  duration. Failed and skipped steps are included, and a step that a failure
  pre-empted is listed as `not run`. A parallel batch also gets its own span.
  The plain run output prints these as a table after the verdict.
  `warden run … --timings-json PATH` writes them as a `warden.timings/v1`
  document for a passing or a failing run, so Kiln can file them. The note
  carries the same figures under `timings`. They sit outside the record's
  signed payload, so older verifiers keep verifying every note, and they carry
  their own signature by the same key, which `verify --json` reports as
  `timings_signed`. An SSH signer is asked for one signature only, so a
  hardware key never prompts twice. Its timings stay unsigned, and the run
  says so. A run that ends in an infrastructure error still reports its
  timings, with the outcome `error`. A re-attestation carries no timings of
  its own. Timings never change pass or fail (ADR 0009).

### Changed

- **Behaviour change: doctor judges signers against the roster at the tip
  (#489, ADR 0014 §1, §4–§6).** When the audited branch's tip commits a
  `trusted_keys` roster, `doctor`, `audit`, `evidence`, `fleet`, `axi` and MCP
  judge every note's signer against it: an intact note that is unsigned, or
  validly signed by a key the roster does not name, is unverified (`NOT
  ANCHORED`, `signer_refused`), and so is every commit in the push span it
  claims. A squash whose tree was gated only under such a key is unverified
  (without a roster it is unattributable: see Fixed). `fleet` counts all of these in `untrusted`, not
  `bypassed`, so its exit code is unchanged; `doctor --ci` exits 3 on them.
  This machine's key is not part of the anchor. **New:** `doctor --key`
  (repeatable, or comma-separated; one that names no key is a usage error)
  pins the signers instead of the roster, and `doctor --require-anchor` (the
  `warden-doctor` action's `require-anchor` and `keys` inputs) refuses to run
  when there is neither. A roster warden cannot read stops doctor (exit 1),
  and stops `reattest`, instead of turning the check off. The summary names
  the anchor. `reattest` under a
  roster takes sources only from the roster, no longer from this machine's
  key, so it never writes a note doctor refuses. Without a roster nothing
  changes.
- **Behaviour change: doctor refuses a note whose signature does not verify
  (#489, ADR 0014 §2).** A note that carries a signature which does not
  verify over its payload was changed after it was signed, or forged.
  `warden verify` has always refused it; `doctor`, `audit`, `evidence`,
  `fleet`, `axi` and MCP counted it verified. It is now defective, with the
  reason `signature does not verify`, and `doctor --ci` exits 3 on it. The
  commits in such a note's push span are no longer covered by it (ADR 0014
  row 9): they read as unverified, naming the tip whose note fails, never as
  bypassed. `fleet` counts them in a new `untrusted` column; `audit --format
  json`, `axi` and MCP gain `note_defect`, `cover_refused_by` and
  `cover_refused_why` per commit. An unsigned note is unchanged. Measured
  before release on every adopted repository: 0 of 8,866 notes have an
  invalid signature, so this changes no existing verdict there.
- **A re-attestation no longer carries commit-scoped verdicts (#436,
  ADR 0011). Upgrade note: this refuses notes that verified before.**
  `warden reattest` relocates a proof onto a tree-identical commit, such as a
  squash merge. Some steps judge the commit, not the tree: `rebase`,
  `credentials`, a delta `security-scan`, agent steps, a commit-message lint,
  anything that reads `WARDEN_BRANCH`/`WARDEN_CHANGED_FILES` or git history,
  and every opaque step (a script, a `make` target, an npm script) not
  declared `tree_safe:`. Their verdicts were reached for the source commit
  and say nothing about the squash commit.
  - When the source gate had such steps, `reattest` writes a note only by
    re-running exactly those steps on the target (`--runner ID`, #435, see
    Added), and only if they pass. Otherwise it writes nothing and names
    every reason: no `--runner`, no matching tree scope, a step the target's
    own change needs that the source never ran, a failed re-run, or no
    signing key. It never writes a partial note. For one commit it exits 0
    when the commit now carries a proof and 1 when it does not;
    `reattest --all` exits 0, lists each commit it could not prove as NOT
    proven, and counts them.
  - `warden verify`, `verify --range` and `doctor`/`audit`/`evidence`/
    `fleet` refuse **every** re-attestation whose source gate had
    commit-scoped steps. That includes notes written before this release or
    by an older warden. They recompute the steps from the carried run's
    signed `steps_run`/`agent` and the configuration at the commit's tree,
    and do not trust the note's own list. The refusal names the steps and the
    fix: run the gate on that commit, for example
    `warden run pre-push --attest-only`. That is what Kiln and
    `provenance-main.yml` already do when verify refuses. The gate's note
    replaces the re-attestation.
  - Doctor, audit, evidence and fleet count these commits in a new
    `not_rechecked` bucket. They are neither verified nor bypasses.
  - A gate with no commit-scoped steps sees no change. Its re-attestations
    are byte-identical and verify as before.
  - An older warden still accepts a re-attestation that carries
    commit-scoped verdicts, which this release refuses: upgrade the verifiers
    first. Development builds of this cycle could write a partial
    (`not_rechecked`) note; no release did, and such a note is refused.
  - A re-attestation no longer copies the source run's push span
    (`covers_from`, #439). On main that span named every commit landed since
    the PR branched, so a `--no-verify` push inside it counted as covered.
    `verify --range` and doctor/audit/evidence/fleet now ignore the span of any
    re-attested note, old ones included. An older warden refuses a keyless
    re-attestation written by this release (its carried-original check sees
    the dropped span), so upgrade the verifiers first.
  - Commits published in the push span of a note that is not re-checked are
    counted as not re-checked, not as covered, as `verify --range` reports
    them.
  - Expect existing squash-merge re-attestations in repos with commit-scoped
    gates to stop verifying. Kiln then re-runs the gate on such a commit
    once, the next time it builds it. Commit-scoped steps can fail on the
    squash commit (a changelog or release-notes check, a message lint), which
    blocks delivery of that commit until a later one fixes it.
    `kiln verify <image> --dir` reports the source gate as failed for
    artifacts built on such a note; re-run the gate on the source commit to
    restore it.
- **The pre-push gate never rebases or pushes on its own (#462).** The
  `rebase` step used to rebase a branch that was behind its base, and warden
  then pushed the rebased commit in place of the one you pushed, moving your
  local branch with it: a history rewrite nobody asked for, which invalidates
  reviewed commits and drops merge commits. The step now checks the branch
  against its base in memory (`git merge-tree`) and changes nothing. A branch
  that merges cleanly is pushed as you made it, by git; one that conflicts is
  refused with the conflicting files and the exact commands (`git merge
  <base>`, or `git rebase <base>` then `git push --force-with-lease`). A
  fast-forward push of a branch behind its base, which 0.48.2 refused, now
  passes. The step keeps its name, so configurations are unchanged. It needs
  git 2.38 or later, and fails closed with an older git.
- **Hooks pin only releases (#468, #470).** Every `warden run` re-pinned the armed
  hook shims to the running binary when it was newer than the pin, and a
  development build's pseudo-version (`v0.48.3-0.2026…-<rev>+dirty`) counts
  as newer: running one gate from a local build silently made every later
  push from that clone pin, and without a warden on `PATH` download, a
  version no release exists for. Now a run re-pins on its own only when the
  running binary is a stamped release (`vMAJOR.MINOR.PATCH`: no prerelease,
  pseudo-version, `+dirty`, `dev+` or unstamped build) strictly newer than
  the pin, and says so (`warden: hooks re-pinned v0.47.1 → v0.48.0`); it
  never downgrades. Otherwise it prints the drift and the exact
  `warden hooks repin vX.Y.Z` command and changes nothing. `warden hooks
  repin`, `warden init` and `warden hooks enable` follow the same rule: from
  a non-release build they refuse unless given a release (`warden hooks
  repin vX.Y.Z`, `--pin vX.Y.Z`). A run never replaces a pin it cannot
  order: only an empty pin or an older release is re-pinned, so a `dev+…`
  or unparsable pin stays, and an unstamped build's `0.9.0` is refused as a
  pin. When the pin is newer than the running release, the notice suggests
  upgrading warden, not re-pinning to the older version. `0.48.0` and
  `v0.48.0` are the same pin; a version with whitespace is not a release.
  Release binaries report exactly their tag as `--version`, which both
  release jobs check before publishing (#470).
### Deprecated

- **`hooks:` in `.warden.yaml` is deprecated (#474).** It never decided
  which hooks run: hooks are armed per clone with `warden init --hooks` and
  `warden hooks enable|disable`. A command run in a repository whose config
  sets it now warns on stderr, once, naming those commands. The key still
  parses, so nothing fails. `warden init` and `warden import --write` no
  longer write it. **Remove it from your `.warden.yaml`**: a later minor
  release will stop accepting it, and an older warden accepts a config
  without it, so removing it is safe on every version.

### Fixed

- **The signing key is created once, whole (#506, #507).** Two warden
  processes starting together on a machine with no key yet (hooks or
  watchers in two worktrees, parallel jobs sharing a config directory) could
  both create it. One could read the key half-written and run with no key:
  a watcher exited with "staged watch needs a local signing key", or a gate
  wrote an unsigned note ("no signing key is available on this machine") or,
  under `signing.required`, refused. Or the later write replaced the
  earlier, and the first process signed notes with a key that exists nowhere.
  Such a note's signer is not the key `warden key show` prints, so no roster
  holds it and the note reads as unverified for good. To tell, compare the
  `signer` that `warden verify --commit <sha> --json` reports for the note
  with the fingerprint `warden key show` prints on the machine that wrote
  it. If they differ and that machine never had another key (no rotation,
  no SSH signer), the note was signed by a lost key; running the gate on
  that commit again (`warden run pre-push --attest-only` with it checked
  out) replaces the note with one signed by the machine's key and publishes
  it. The key file now
  appears atomically with its full content, and a process that loses the
  race loads the winner's key. Every release before this one has the race.

- **`verify --range` reads a merge tip's span (#491).** With merges
  skipped (the default, and the `warden-gate` action's setting), a merge
  commit's note was never read as a span cover. So when a published branch
  was updated by merging the base into it, the documented way, every commit
  that went out in that gated push below the merge read as "no warden note".
  That was a false red: the gate had run. Skipping a merge now means only
  "don't require a note on it". Its note still covers its span, under the
  same bar as any cover: it must attest itself, be signed by a trusted key,
  and not be an affected-scope run. The merge itself stays unjudged.
- **Audit agrees with doctor on every commit (#493).** `audit --format
  markdown` called a span-covered commit `unverified`, and audit text and
  markdown called unpushed and pre-span commits "no warden note", where
  doctor says covered, `UNPUSHED` and `UNATTRIBUTABLE`. doctor, audit and
  evidence now render every commit from one label, and a
  `CommitStatus.Verified` predicate is the one "verified" every surface
  reads, so evidence never exports a refused note as verified.
- **A squash gated under a key you do not trust no longer reads as a bypass
  (#485).** `doctor`, `fleet`, `audit`, `evidence` and `axi` called a commit
  "bypassed" when its exact tree had been gated and signed, but by a key the
  observing machine does not trust, while counting a commit signed by that
  same key as verified. Such a commit is now **unattributable**: it names the
  tree-identical source and the key (`untrusted_source_from`,
  `untrusted_signer` in `audit --format json` and `axi`), stays unverified and
  an evidence exception, and is never offered as a `reattest` source.
- **The `rebase` check closes its gaps (#466).** Only "no merge base" (git's
  exit 1) skips the step as an orphan branch; git failing any other way fails
  it. In a shallow clone a missing merge base is reported as the history not
  being there, with `git fetch --unshallow <remote>`, instead of a skip. The
  conflict advice for rewriting a published branch leases the tip warden saw
  (`git push --force-with-lease=<branch>:<tip> <remote> <branch>`) and an
  unpublished branch gets a plain `git push`; no advice uses a bare force.
- **`init` and the hook toggles no longer rewrite `.warden.yaml` (#445).**
  On a repository with a committed config, `warden init --hooks=pre-push`
  rewrote the tracked file to `pre_commit: false` without a word, and the
  next commit shipped that change to the team's gate policy. A committed
  `.warden.yaml` is the repository's shared policy; which hooks one clone
  installs is that clone's choice. `init`, `hooks enable` and `hooks
  disable` now install or remove shims only and leave an existing config
  byte-identical; `init` says so. A repository with no config still gets a
  starter one recording the selection. `init` still refuses an existing
  `.warden.yaml` it cannot read (no permission, a directory, a dangling
  symlink) before writing anything.
- **A replaced `.warden.yaml` keeps its permissions.** `warden import
  --write` replacing a config its owner had made 0600 left it 0644; the
  replacement now keeps the existing file's permission bits.

### Documentation

- **`hooks:` in `.warden.yaml` is documented as advisory (#474).** It
  records the hooks a repository intends to have armed; nothing installs,
  arms or runs hooks from it. Hooks are armed per clone with `warden init
  --hooks` and `warden hooks enable|disable`. The README example said
  nothing, so it read as the switch for the gate.

### Security

- **Notes are read hash-verified (#460).** `ReadNote` and `NotedCommits`, which
  every unpinned verify, `verify --range`, `doctor`, `reattest` and
  `attest-external` read notes through, now read the notes commit, its trees
  and each note blob with the same hash-checking reader as #456, past replace
  refs, at any fanout depth. Before, a note blob whose bytes were another
  commit's note, or a replace ref on it, made a commit read as carrying that
  other commit's signed record; a substituted notes tree made a noted commit
  read as un-noted. Each is now an error. The notes ref itself is still read
  as the repository has it (#460's second part).
- **Gate steps no longer inherit the descriptors warden was started with
  (#486).** Go opens warden's own files close-on-exec, but a descriptor the
  parent process left open (a shell, git, a CI runner, an agent harness)
  reached every step, and a step runs repository code. On Unix, warden now
  marks every inherited descriptor above stderr close-on-exec at start, so
  steps and every other child get only stdin, stdout and stderr. One
  consequence: a GNU make jobserver passed through warden no longer reaches a
  step that runs make, which then warns and runs serially.
- **warden never writes a config through a symlink.** A dangling
  `.warden.yaml` symlink made `init` write its starter config at the link's
  target, outside the repository. Writing the config now refuses a symlink
  or any other non-regular file, and replaces a regular one atomically (a
  temporary file renamed over it). `warden import --write` still replaces
  an existing regular `.warden.yaml`, as documented; `init` never does.

## [0.48.2] - 2026-12-11

The pre-push gate no longer rewrites a branch you did not ask it to rewrite,
and when it does push a commit that replaces yours, your index and working
tree move with the branch instead of showing a revert of the new commit.
`golang.org/x/net` moves past GO-2026-7052.

### Fixed

- **The pre-push gate no longer force-pushes a rewrite you did not ask for
  (#409).** Its rebase step used to rebase every branch onto its base, which
  linearised the merge commit you made to bring a PR up to date, and warden
  then pushed the rebased commit with `--force-with-lease` and reported it as
  "your gated commit". Now a branch that already contains its base is not
  rebased, so the merge commit you made is what gets pushed. And when the
  gate's result would force-update the remote while your own push would not,
  warden refuses before anything moves. Nothing is pushed, your branch stays
  where it was, and the message names both commits and the two ways forward.
  A push you forced yourself still goes through as before, because git runs
  the hook for a non-fast-forward ref only when you forced it.
- **A push that replaces your commit no longer leaves a phantom diff (#425).**
  When the gate pushed a rebased commit, warden moved the checked-out branch to
  it but left the index and working tree at your old commit. `git status` then
  showed a staged revert of everything the rebase brought in, and the next
  commit made that revert real. The index and files now move with the branch,
  and your uncommitted edits carry over. If one of them touches a file the new
  commit changes, warden leaves the branch where it was instead. A branch
  checked out in another worktree is not moved underneath it.
- **A push warden performs says which commit landed.** "local branch
  fast-forwarded" was printed for every push warden made, including one whose
  commit a step had replaced. When the commit differs from the one you pushed,
  the message now names both.

### Security

- **`golang.org/x/net` v0.64.0** fixes GO-2026-7052 in its HTTP/2 server
  code, which govulncheck reports as reachable from warden's feedback
  rendering. It is an indirect dependency.

## [0.48.1] - 2026-12-10

`warden init` adopts a repository that has no commit yet, and its first commit
is inside the audit. A step that rejects a change without output is described
accurately, new configs are written without default-valued keys, and the
Homebrew cask leaves macOS's quarantine check to the notarized binary.

### Changed

- **The Homebrew cask no longer strips the macOS quarantine attribute.** The
  binary has been Developer ID signed and notarized since 0.47.0, so
  Gatekeeper accepts it as Homebrew delivers it: on v0.47.1, `spctl -a -t
  install` on a quarantined download reports "source=Notarized Developer ID".
  The install step existed only to get an unsigned binary past Gatekeeper.
- **`warden init` and `warden import --write` write only the settings they
  set.** The starter `.warden.yaml` was about sixty lines, most of them keys
  holding their default — `timeouts: {}`, `predictive_cache: []`, a
  `signing:` block of `false`s — which read as decisions somebody had made.
  A default-valued key is now left out; the hooks block is always written in
  full. The file loads to the same configuration, and no existing file is
  rewritten.

### Fixed

- **`warden init` works in a repository that has no commit yet.** It used to
  exit 1 with `rev-parse HEAD: … unknown revision` — after writing
  `.warden.yaml` and installing both hooks. The hooks then refused every
  commit, the first one included, because the gate could not name a branch
  that had no commit on it; the only ways out were `--no-verify` or deleting
  the hooks. Now `init` records that the repository was adopted before its
  first commit, and `git commit` gates that commit against exactly the staged
  tree. `warden doctor` on a branch with no commits says so instead of failing
  on a git error.
- **The first commit of such a repository is inside the audit.** An adoption
  point is exclusive — it names the last commit that predates the gate — so
  recording the first commit would have left the one commit made under the
  gate outside `warden doctor`, `warden audit` and `warden evidence`, where a
  bypass of it could never be reported. The point is recorded as the start of
  history instead, and shown as `the first commit (inclusive)`. JSON surfaces
  carry the value `root` in the adoption field. **A warden older than this
  release cannot read that adoption file** and fails `doctor` on it; the file
  is per-clone (`.git/warden/adoption`), so this only bites a machine that
  downgrades.
- **A fresh clone audits the same range as the clone that adopted.** With no
  recorded adoption point, warden derives one from the notes: the parent of
  the earliest noted commit. When that commit was the root it has no parent,
  and warden returned the root itself — which, being exclusive, dropped the
  root from the audit. A noted root commit is now in the audit on every clone.
  This can add one commit to the count `doctor` reports on such a clone.
- **`warden init` changes nothing when it refuses.** A `pre-push` hook that
  warden did not install made `init` stop — with `.warden.yaml` already
  written and warden's `pre-commit` hook already installed, so the repository
  was half-gated with no adoption point. Every refusal is now decided before
  the first write. On a branch with no commits in a repository that has
  history elsewhere (`git switch --orphan`), `init` refuses and says to run it
  from a branch with history.
- **The Go starter lint says which files it rejected.** The pre-filled command
  was `test -z "$(gofmt -l .)" && go vet ./...`, which discards the list of
  unformatted files and exits 1 in silence; the gate then reported a failed
  step with nothing to act on. The starter now prints
  `gofmt needs to format <file>` for each one. Only newly written configs get
  it — an existing `.warden.yaml` is not rewritten; replace the `lint` command
  by hand to pick it up. It uses `awk`.
- **A step that fails without output is no longer described as "usually
  killed" when it exited normally.** For an ordinary exit status (1–125) the
  `step/no-output` finding now says the command ran to completion and
  rejected the change without saying why — the usual cause being a check that
  reports only through its exit status. Signals, timeouts and commands that
  could not start keep the old explanation.

## [0.48.0] - 2026-12-08

The security-scan gate honours nox's VEX dispositions, container evidence from
Docker's containerd image store names the image that ran, and releases build
with Go 1.26.12 and refreshed dependencies.

### Added

- **The security-scan gate honours nox's VEX dispositions.** A finding that nox
  marks `vex_not_affected` or `vex_fixed`, from an OpenVEX document configured
  with `policy.vex_path` in `.nox.yaml`, no longer blocks a push, the same as a
  baselined finding. `vex_under_investigation` still gates, and so does any
  status warden does not recognise. Before this, a repository that adopted VEX
  had its pushes blocked by the very findings the VEX document records as not
  affecting it, even when those findings were also baselined.

### Fixed

- **Container evidence from Docker's containerd image store names the image
  that ran.** On that store (the default on new Docker 29 installations),
  `docker image inspect` reports the image's target descriptor, not its config.
  warden recorded that digest as `image_id` with `image_id_kind: config`, so a
  multi-platform image was signed as its index digest under the label of a
  config digest. warden now records the platform manifest that runs, with
  `image_id_kind: manifest`, keeps the index in `image_index_digest`, and fails
  container selection when the descriptor does not resolve to exactly one
  manifest for the selected platform. Podman, nerdctl, Apple and Docker's
  classic store are unchanged.

### Security

- **Built with Go 1.26.12** (was 1.26.10). 1.26.11 fixed GO-2026-6859 in
  `net/http`; 1.26.12, released on the day of this release, carries further
  security fixes to `mime`, `mime/multipart` and `net/http`.
- **Dependencies moved past reported advisories:** `go.klarlabs.de/mcp`
  v1.31.0, which requires the `gorilla/websocket` revision that fixes
  GO-2026-6278 (no tagged websocket release carries it yet); OpenTelemetry
  v1.48.0 (GO-2026-6975); and `golang.org/x/crypto` v0.60.0 (GO-2026-5932).
  `x/net`, `x/sys` and `x/text` moved with them. `govulncheck` reports no
  vulnerabilities at symbol, package or module level.

### Changed

- **The GitLab CI component defaults to warden 0.48.0.**
- **Every entry in warden's own nox baseline states why it is there.** Entries
  that no longer matched a finding were removed, and test repositories use a
  git identity that is not an email address instead of baselining it.

## [0.47.1] - 2026-11-09

Rebuild with refreshed `golang.org/x` dependencies. No change to warden's
behaviour or configuration.

### Security

- **The release binaries embed `golang.org/x/net` v0.62.0** (was v0.60.0),
  clearing GO-2026-6866 and GO-2026-6860 from scanners that read module
  versions out of a binary. `govulncheck` finds neither reachable from warden's
  code, at this version or at 0.47.0. `x/crypto` (v0.58.0), `x/sys` (v0.49.0),
  `x/text` (v0.43.0) and `x/term` (v0.47.0) moved with it. GO-2026-5932 in
  `x/crypto` is still reported at module level: no tagged `x/crypto` release
  carries its fix yet, and warden does not call the affected code.

### Changed

- **The GitLab CI component defaults to warden 0.47.1.** A test now fails when
  the component default falls behind the newest released version in this
  changelog.

## [0.47.0] - 2026-11-04

Sign and notarize the macOS binaries, and build releases with goreleaser
2.19.0. No change to warden's behaviour or configuration.

### Added

- **The macOS binaries are signed with a Developer ID certificate and
  notarized by Apple.** Gatekeeper used to block a warden downloaded from the
  release page in a browser ("cannot be verified") until the user removed the
  quarantine attribute by hand; the Homebrew cask removed it for them. goreleaser
  signs and notarizes the darwin binaries on the Linux release runner, before
  archives and checksums are made, in both the release job and the npm job.
  The release refuses to start without the five signing secrets, since an empty
  one would otherwise ship unsigned binaries from a green run, and afterwards
  checks that each darwin binary carries a Developer ID signature.

### Changed

- **Releases are built with goreleaser 2.19.0** (was 2.16.0), in both the
  release job and the npm job, which still pin the same exact version.
- **The Homebrew cask no longer prints a deprecation warning on install.**
  Homebrew deprecated the raw-Ruby `postflight` stanza, and every
  `brew install --cask warden` warned the user and asked them to report it to
  the tap. The quarantine strip is now a declarative `postflight_steps` block,
  which goreleaser 2.19 can generate. Steps take no conditionals, so the old
  `xattr -h` probe is gone; `xattr -dr` exits 0 whether or not the attribute is
  set.

## [0.46.1] - 2026-10-31

Let `--attest-only` attest a commit that is behind its integration base.

### Fixed

- `--attest-only` no longer rebases (#366). The rebase step skipped nothing in
  that mode, so a commit behind its integration base — a release tag, a push
  that is not at main's tip — was rebased onto main and then refused with "tree
  rewritten during an attest-only run". It now attests the commit as it is.

## [0.46.0] - 2026-10-25

Bound the build cache warden keeps under `.git/`, add `warden clean`, and add
the `strict@3` profile, which requires and signs a finite timeout on every
required shell step. Upgrade CI verifiers and developer binaries before
selecting `strict@3`.

### Added

- **The build cache is bounded, and `warden clean` removes it (#363).** Nothing
  used to shrink `.git/warden/build-cache`, and a Rust target dir there grew
  without limit. After each run warden measures the cache and removes it whole
  if it is over the bound. The default bound is 5 GiB.
  `WARDEN_BUILD_CACHE_MAX` overrides it (`500MiB`, `2G`, …; `0` = unbounded).
  The cache is measured at most once an hour per clone, and measuring stops
  once it passes the bound: walking a 15 GiB cargo target took 15-19s.
  It is an environment variable, not a config key, so older wardens keep
  loading the config. Runs hold the cache under a shared file lock while their
  steps use it. Eviction takes the lock exclusively without waiting and skips a
  busy cache. Eviction is best-effort and never fails a run or changes its
  verdict. `warden status` shows the size against the bound.
  `warden clean --legacy-containers` also removes stopped, unlabeled
  `warden-<nonce>` containers from releases before v0.38.0, which the orphan
  sweep cannot attribute and so never removes.

- **`strict@3`: a finite timeout on every required shell step.** ADR 0008
  accepted this for `strict@2`, but `strict@2` shipped in 0.44.0 without it,
  and a published profile version never changes, so it arrives as version 3:
  everything in `strict@2`, plus a load error for a required shell step
  (`lint`, `test`, `security-scan`) whose `timeout` is missing or `"0"`. warden
  enforces that deadline itself, so a `strict@3` note signs the deadline applied
  to each step that executed (`deadlines_ms`), and `verify --min-profile
  strict@3` requires one for every required pre-push shell step. `strict@2` is
  unchanged, and only `strict@3` notes carry the new field, so every other note
  keeps the payload released verifiers check. Upgrade CI verifiers and every
  developer binary before selecting it: an older warden rejects the name. See
  [strict version 3](docs/container-execution.md#strict-version-3).

- Original pre-CI shadow-plan capture with run/attempt/commit binding and
  independent job-timing checks in the advisory measurement report. Older
  runs are explicitly labelled retrospective; planner failure keeps CI enabled.

- Advisory CI measurement for Warden itself: protected always-run inventory,
  explicit historical baseline, retained shadow plans and completed-job reports.
  Existing CI gates remain enabled; the bootstrap establishes no job equivalence.

## [0.45.0] - 2026-10-23

Evaluate protected CI reuse in shadow mode before enabling skips, and compare
completed GitHub runs using explicit job mappings and a historical baseline.
The standalone report script requires Python 3.9 or newer and authenticated gh.

### Added

- Shadow rollout for protected GitHub and GitLab job plans: report matching
  contracts while every downstream job remains enabled. GitHub exposes the
  full plan for later measurement.
- Read-only GitHub completed-run reporting with an explicit baseline and exact
  job mapping. Separates observed skips and duration differences from historical
  estimates, flags eligible remote failures, and leaves missing measurements
  unknown. No billing or causal savings claim.

## [0.44.0] - 2026-10-23

Shift CI checks left with protected per-job reuse plans, GitHub and GitLab
consumers, and enforceable initial container bounds through `strict@2`.
Upgrade CI readers before enabling signed observations or the new profile;
older pinned readers reject the new signed field. Reuse eligibility and verifier
timings do not establish actual skipped jobs or saved CI minutes.

### Added

- **Forge consumers for protected CI job plans.** The GitHub `warden-plan`
  composite action publishes explicit per-job reuse lists and measured verifier
  overhead. The GitLab component accepts opt-in `job-policy` with a fresh plan
  artifact and per-job predicate. Both require protected policy outside the
  candidate checkout; invalid or unavailable plans authorize no reuse. Planning
  does not globally validate a commit or claim saved CI minutes.

- **Protected CI job plans.** `warden ci plan --policy jobs.json --key fingerprint`
  maps named jobs to existing execution requirements, producing independent
  run/skip decisions, reasons, a resolved commit and verification timings. JSON
  includes deterministic run/reusable job lists. Explicit trusted keys are
  required; missing or mismatching evidence keeps jobs running. Planning checks
  one verified provenance snapshot and publishes no attestation. Contracts with
  explicit cached or skipped outcomes are refused by requirements verification.

- **`strict@2`: observed initial container bounds.** Requires explicit memory, CPU
  and process limits and signed observations. Local shell checks fail on missing,
  unbounded or looser initial bounds, swap, or unknown/non-loopback routes.
  Protected profile verification checks fresh signed finite bounds and route
  evidence; version 3 requirements enforce specific numeric ceilings. Workspace
  aggregates are refused until they retain individual measurements. Bare `strict`
  and all version 1 digests stay unchanged. Upgrade readers before adoption.

- **Signed initial container observations and requirements version 3.** Fresh
  probes enter the evidence chain; `execution.attest_observations: true` opts
  into the structured signed-note field after readers upgrade. It defaults off
  so upgrading a writer does not immediately invalidate notes for older readers.
  Protected CI step requirements
  can set `observed_limits` to refuse missing or insufficient cgroup bounds and
  route evidence. The probe streams before the command starts, replacing the
  workload-writable probe file. This observes initial state under the trusted
  engine and image; it does not continuously monitor the command. Cached results
  and per-workspace aggregates carry no fresh observation.

- **`execution.limits`: memory, CPU and process limits for container
  checks.** A runaway `lint` or `test` in a container could exhaust the
  machine or the engine's VM. `execution.limits` takes `memory` (whole MiB,
  GiB or TiB; swap is capped at the same size), `cpus` (a decimal) and
  `pids`, and passes them to Docker, Podman and nerdctl as `--memory`,
  `--memory-swap`, `--cpus` and `--pids-limit`. Apple `container` takes
  whole CPUs and has no process limit, so a `pids` limit or fractional
  `cpus` rules it out: discovery moves on to the next engine, or, with
  `runtime: apple`, the check fails naming the limit. Host steps, native
  steps and agent steps are not bounded. The flags are only a request, so
  each container check also reads its own bounds before its command runs
  (cgroup v2 limits, and its routes for `network: none`) and the step's
  summary says where they fall short of the request: an engine that ignored
  a limit, a cgroup v1 host, routes under `network: none`. A shortfall does
  not change the verdict. Fresh initial observations can enter signed provenance through the opt-in;
  protected
  requirements version 3 can enforce resource bounds and route evidence.
  Upgrade CI verifiers before enabling the opt-in, since older pinned verifiers
  reject notes with the new signed field. `strict@1` remains unchanged.
  An older warden rejects the key, so every machine and CI runner needs this
  release before a repository adds it. See
  [resource limits](docs/container-execution.md#resource-limits).

### Fixed

- **A strict pre-push executes its required steps even on a cache hit.** A
  repository under `profile: strict` that declared `cache:` inputs for a
  required step run natively (`credentials`, `security-scan`, `review`)
  could pass its pre-push on a host cache hit; the note then recorded that
  step `cached`, and `verify --min-profile strict` refused the note in CI.
  The gate now executes each step the run's profile requires executed, so it
  never writes a note its own profile refuses. Required shell steps already
  ran in a container under strict, where the cache is off; other steps, and
  `standard`, keep their cache. Pre-commit is unchanged. `strict@1` itself
  is unchanged: this is gate behavior, not part of the definition.

## [0.43.0] - 2026-10-22

A minor release with one breaking change for agent workflows: the MCP
`run_trigger` tool and `warden axi run-trigger` never approve a gate, in any
repository. A run they start that needs approval (a rule's
`require_approval`, or a high-severity finding) now ends `needs_approval`,
with nothing pushed and no note written, where it used to pass on the
agent's own `warden-auto` approval in a repository with no profile or under
`permissive`. A person approves it by running `git push` from an interactive
terminal. Clean runs and the interactive and hook paths are unchanged.
0.42.0 announced this and warned on each affected run. Where no human
approval was intended, drop `require_approval` from the rule before
upgrading ([#295](https://github.com/klarlabs-studio/warden/issues/295)).

### Changed

- **The agent surfaces never approve a gate, in any repository.** The MCP
  `run_trigger` tool and `warden axi run-trigger` used to answer the approval
  gate themselves, as `warden-auto`, in a repository with no compliance
  profile or under `permissive`, so a rule's `require_approval` (or a
  high-severity finding) was met by the agent that asked for the run, and the
  note recorded an approval no person gave. They now refuse everywhere, as
  they already did under `standard` and `strict`: such a run ends
  `needs_approval`, with nothing pushed and no note written, and its message
  says a person must approve by running `git push` (or `git commit`) from an
  interactive terminal. **This changes the outcome of agent-started runs that
  reach the gate from `passed` to `needs_approval`.** `axi run-trigger` still
  exits 0 and reports the outcome in its output; MCP clients see it in
  `summary.outcome`. Clean runs, and the interactive and hook paths (`git
  push`, `warden run`, the TUI), are unchanged. Where no human approval was
  intended, drop `require_approval` from the rule. 0.42.0 announced this and
  warned on each affected run; that warning is gone with the behavior it
  described. See [#295](https://github.com/klarlabs-studio/warden/issues/295)
  and [agent profiles](docs/agent-profiles.md#approval-on-the-agent-surfaces-runtime).

## [0.42.0] - 2026-10-22

A minor release that announces a change to who approves an agent's run. The
MCP `run_trigger` tool and `warden axi run-trigger` answer the approval gate
themselves, as `warden-auto`, in a repository with no compliance profile or
under `permissive`; such a run now carries a warning saying no person
approved it. The next minor release stops them approving in every
repository, as `standard` and `strict` already do: a run that needs approval
will end `needs_approval`, with nothing pushed and no note written, until a
person approves from an interactive terminal. Before upgrading to that
release, drop `require_approval` from rules where no human approval was
intended ([#295](https://github.com/klarlabs-studio/warden/issues/295)).
Nothing else changes behavior.

### Changed

- **The agent surfaces say when they approved a gate themselves, and that
  this is ending.** Without a profile, or under `permissive`, the MCP
  `run_trigger` tool and `warden axi run-trigger` answer the approval gate
  as `warden-auto`, so a rule's `require_approval` (or a high-severity
  finding) is met by the agent that asked for the run. Such a run now
  carries a warning saying no person approved it. **Announcement:** a later
  minor release will stop these surfaces approving in every repository, as
  `standard` and `strict` already do; a run that needs approval will end
  `needs_approval`, with nothing pushed and no note written, until a person
  approves from an interactive terminal. Repositories with no
  `require_approval` rule and no high-severity findings are unaffected. To
  prepare, drop `require_approval` where no human approval was intended. See
  [#295](https://github.com/klarlabs-studio/warden/issues/295) and
  [agent profiles](docs/agent-profiles.md#approval-on-the-agent-surfaces-runtime).

## [0.41.0] - 2026-10-21

A minor release that widens monorepo mode. Discovery now reads Cargo
workspaces (ecosystem `rust`) and follows Nx `implicitDependencies` between
JavaScript workspaces, and it reads only the ecosystems
`workspaces.discover` names, so a broken manifest of an ecosystem a repository
does not use can no longer block its commits. A change to the root
`Cargo.toml`, `Cargo.lock` or the Rust toolchain and Cargo configuration
files checks every workspace. Releases before 0.41.0 reject `rust` in
`workspaces.discover`: add it only once every machine and CI runner runs
0.41.0.

### Added

- **Preview: Cargo workspaces, and Nx `implicitDependencies`.** Workspace
  discovery read only JS and `go.work` manifests, so in a Rust monorepo every
  crate's files belonged to no workspace and any change selected everything.
  `workspaces.discover` now accepts `rust`: the members of the root
  `Cargo.toml`'s `[workspace]` (`members` globs, `exclude`, the root package,
  and every in-repository crate a member reaches by a `path`, which Cargo makes
  a member too), with an edge wherever a normal, dev, build or
  target-specific dependency reaches another member through `path`,
  `workspace = true` or a root `[patch]`/`[replace]`. A path that leaves the
  repository is no edge. A root `Cargo.toml` and `Cargo.lock`, and
  `rust-toolchain.toml` and `.cargo/config.toml`, select every workspace. For
  JS workspaces, an Nx `implicitDependencies` entry (in `project.json` or the
  `package.json` `"nx"` object) naming another workspace's project now adds an
  edge; Nx projects outside the package manager's workspaces are still not
  discovered, because Nx infers their edges from source imports. Manifests are
  read from git objects only, as before, with a TOML parser
  (`github.com/pelletier/go-toml/v2`) as the one new dependency. A root
  lockfile change still selects every workspace: attributing a
  `pnpm-lock.yaml` change to the importers it touches cannot account for
  shared entries and hoisted packages. See
  [monorepo mode](docs/monorepo.md#where-workspaces-come-from).

### Changed

- **Discovery reads only the ecosystems `workspaces.discover` names.** A run
  already ignored workspaces of other ecosystems, but it read and validated
  their manifests first, so a broken manifest of an ecosystem a repository
  never asked for could fail its commit, and `warden workspaces` listed every
  ecosystem whatever the configuration said. Discovery now reads nothing
  else, at every hook and in `warden workspaces` and `--affected`, which also
  keeps a Cargo crate that shares a directory with a JS package (a native
  Node addon) from colliding with it unless both are discovered. Without a
  `workspaces:` block, `warden workspaces` still previews every ecosystem. A
  workspace's malformed `project.json` is now an error naming it.

## [0.40.0] - 2026-10-21

A minor release in which monorepo mode records what it checked. Under
`workspaces.select: affected`, a pre-push now checks only the workspaces a
change affects, measured from the nearest earlier commit whose signed note
records a trusted full run, and writes an affected-scope note saying so.
Without such a commit, a signer, or for an attest-only run, it checks
everything. Verifiers refuse an affected note by default, as 0.39.0 already
does; `warden-verify` now reports which workspaces a note checked, so CI can
run only the rest. Upgrade every verifier to 0.39.0 or later before setting
`select: affected`: an older verifier that pins a key refuses every scoped
note, and one that verifies without a key reads an affected note as
validated.

Upgrade every verifier (CI, `warden-verify`, the GitLab component) to 0.39.0
or later before turning on `workspaces.select: affected`: a pinned verifier
older than 0.39.0 refuses every note that records a scope, full ones included.

### Added

- **Preview: pre-push runs only the affected workspaces, and the signed note
  says so.** Under `select: affected`, per-workspace steps ran for the affected
  workspaces only at pre-commit; every push still ran them for every
  workspace, however small the change, because nothing recorded that a push
  had checked less. A pre-push run now measures its change from an anchor:
  the nearest first-parent ancestor (within 500 commits) whose note is a
  signed full-scope run by a trusted key (the committed `trusted_keys`
  roster, or without one this machine's key), whose checks ran on that
  commit's own tree, under the same configuration and per-workspace commands.
  It runs the per-workspace steps for the workspaces changed since then and
  their dependents, and records a signed `scope` in the note: kind, selection
  version and digest, anchor, tree, the workspaces each step ran for, why
  each was selected, and removed workspaces. An affected note never anchors,
  so a partial check always rests on a full one. The run checks every
  workspace instead, and records a full scope naming why, when no anchor
  qualifies, when no signing key is available (an unsigned partial note would
  prove nothing), under `--attest-only`, when a selection rule forces full, or
  when a step that keeps its writes runs at or after a per-workspace step; all
  of these are decided before any step runs. The run refuses to write an
  affected note, and pushes nothing, if the tree the checks ran on is not the
  pushed commit's tree or if the note could not be signed. The run's output,
  the forge commit status (scope first, ahead of what the forge clips) and
  the PR comment name the scope. Every verifier refuses an affected note by
  default, as 0.39.0 already did. With `select: all`, or a push with no
  per-workspace step, notes are byte-identical to before. Before searching,
  the run fetches the remote's notes fast-forward only, so a full-scope note
  CI wrote can anchor. See [monorepo mode](docs/monorepo.md#at-pre-push-affected-scope).
- **Preview: CI can skip the workspaces an affected-scope note checked.**
  An affected note fails verification, so CI gated on `warden-verify` reran
  every workspace for it, including the ones the push had just checked on the
  same tree. `warden verify --json` now works for one commit, with the same
  exit code, and reports `scope` (`full`, `affected` or `none`) and
  `validated_workspaces`: every workspace for a verified commit, and for an
  affected note refused for its scope alone (bound to the commit, signed by a
  pinned key, local, passing every other check asked for, its checks run on
  the tree git holds for the commit) the workspaces it selected. The
  `warden-verify` action publishes them as its `scope` and
  `validated-workspaces` outputs, read from that JSON with `jq`, and only
  when the JSON agrees with the exit code; anything else, including an older
  warden or a runner without `jq`, reports `none` and `[]`. `validated` is
  unchanged: an affected note still reports `false`. See
  [CI provenance-skip](docs/ci-provenance-skip.md#monorepo-mode-skip-only-the-workspaces-already-checked)
  for a workflow that runs only the remaining workspaces and still ends in
  one check covering all of them. The GitLab component does not publish a
  scope yet.

### Changed

- **`doctor`, `audit`, `evidence` and `fleet status` count an affected-scope
  note as gated, not verified.** A note recording an affected scope has an
  intact chain, so the provenance reports would have counted it, and the
  commits its push span published, as verified, while `warden verify` refuses
  the same note. They now count such commits in their own bucket, shown as
  `affected n/m` with a `~` glyph: gated by a partial check, neither verified
  nor a bypass, and not something doctor's exit code fails on. The JSON
  outputs gain `affected` (audit, fleet, MCP and axi audit),
  `gated_affected_scope` (evidence) and a per-commit `scope`, and audit
  exports such a commit with `validated: false`. `warden audit`'s text report
  also lists a commit published inside a gated push span as covered, as
  doctor already did, instead of as unverified. The evidence digest of a
  population without an affected-scope commit is unchanged.

## [0.39.0] - 2026-10-21

A minor release that brings monorepo mode as a preview. `warden workspaces`
reads a repository's npm, yarn, pnpm and `go.work` workspaces from committed
manifests, without running a package manager, and shows which workspaces a
change affects. Steps under the new `per_workspace:` key run once per
workspace: at pre-commit for the affected workspaces and their dependents, at
pre-push for all of them. Notes do not record a workspace scope yet. This
release also teaches every verifier to refuse a note that records a partial
run, ahead of the release that writes one, so upgrade your CI verifiers first.
`workspaces:` and `per_workspace:` are new configuration keys: add them only
once every machine and CI runner runs 0.39.0.

### Added

- **Preview: `warden workspaces` shows a monorepo's workspaces and what a
  change affects.** warden had no notion of a workspace: a monorepo was one
  directory, and every check ran on all of it. The new read-only command lists
  the workspaces committed at HEAD with their dependencies (pnpm
  `pnpm-workspace.yaml`, npm and yarn `workspaces`, and `go.work` modules,
  including `use .`). With `--affected --base <rev>` it selects the workspaces
  changed since the merge-base, plus everything that depends on them, and
  says why each was selected, or which rule made the selection cover every
  workspace (a root lockfile, a root manifest, `.warden.yaml`, a path no
  workspace owns). Manifests are read from git objects, never from the working
  tree, and no package manager or go command runs. A manifest that cannot be
  read, or a workspace name warden cannot use, is an error naming the file
  rather than a workspace left out. Dependency cycles between workspaces,
  which real monorepos have (packages that list each other in
  `devDependencies`, Go modules that require each other), are accepted: a
  change to any workspace on a cycle selects the whole cycle and everything
  that depends on it. Nothing in the gate uses workspaces yet,
  and the output may change between releases. See
  [monorepo mode](docs/monorepo.md). warden now depends on
  `golang.org/x/mod` (BSD-3-Clause) to parse `go.work` and `go.mod`.

- **Monorepo configuration, as a preview.** A monorepo could only tell warden
  about its packages by writing a `cd <dir> &&` step per package, each of which
  ran on every push. The new `workspaces:` block names the ecosystems whose
  workspaces warden reads (`discover: [js, go]`), whether per-workspace steps
  run for every workspace or only the affected ones (`select: all|affected`),
  and what a change outside the workspaces means (`global`, `ignore`,
  `unowned`). The new `per_workspace:` block defines a shell check that runs
  once per workspace (`each:`) or in one call naming all of them (`batch:`).
  Both are validated at load: a step is defined under `commands:` or
  `per_workspace:`, never both; each command may use only its own placeholders
  (`{workspace.path}` and `{workspace.name}` for `each:`, `{workspaces.paths}`,
  `{workspaces.names}` and `{workspaces.filter}` for `batch:`), and a
  workspace placeholder anywhere else is refused, because nothing would
  replace it; a glob that no repository path could match (absolute, with a
  backslash, or with an empty, `.` or `..` segment) is refused. Under
  `extends:` both blocks merge with child-wins semantics, `workspaces.global`
  unions so a child cannot drop a path its base marked global, and a child
  that moves a step between `commands:` and `per_workspace:` replaces the
  base's definition. `warden policy explain`, `axi policy-explain` and MCP
  `policy_explain` show the resolved configuration and say what runs where
  (see the next entry). `warden workspaces --affected` applies the `global`,
  `ignore` and `unowned` committed at HEAD. A repository that sets neither block loads, resolves and
  digests exactly as before. Older wardens reject both keys, so add them only after the release
  that ships them runs on every machine and CI runner.

- **Preview: steps defined under `per_workspace:` run once per workspace.**
  The block was validated and resolved, but nothing ran from it: a `test`
  defined there still ran as the repo-wide built-in (skipped, with no command
  configured), and a custom step defined only there failed with "define
  commands.<step>". Such a step now fans out. An `each:` command runs once per
  selected workspace, in its directory; a `batch:` command runs once at the
  root with the whole selection. Every substituted name and path is
  single-quoted, so a directory name holding `$(...)`, quotes or spaces
  reaches the command as one literal word. At pre-commit, `select: affected`
  runs only the workspaces the staged change affects and their dependents
  (measured from `HEAD` to the tree the step runs against, with the selection
  rules); every workspace runs when a rule forces full, when the configuration
  in force differs from `HEAD`'s, or when a step whose writes are kept runs at
  or after a per-workspace step. Pre-push runs every workspace, whatever
  `select` says. A failing workspace fails the step and is named in the
  message (`step test failed in workspace apps/web`); the others still run.
  An empty selection is a skipped pass, never a check that ran. One pool,
  sized by `workspaces.concurrency` (default half the CPUs), bounds every
  per-workspace command of a run, so steps in a parallel batch share it
  instead of multiplying it. Each workspace's result is a `<step>.workspace`
  record in the evidence chain, so a pre-push note for a repo using the block
  gains those records; notes record no workspace scope yet, and a repo
  without `per_workspace:` writes notes exactly as before. Per-workspace steps
  are never cached or predicted, since neither cache is keyed by the
  selection, and a `cache:`, `predictive_cache:` or `diagnostics:` entry for
  one is now a load error rather than a setting that silently does nothing.
  See [monorepo mode](docs/monorepo.md).

- **Verifiers refuse a partial monorepo check before any warden writes one.**
  Monorepo mode will let a push run per-workspace checks for only the
  workspaces a change affects, and record that in the signed note as an
  `affected` scope. Such a record claims less than a full run, and a verifier
  that did not know the difference would have read it as a full validation.
  This release is the reader side, shipped first so your verifiers are ready
  before any warden writes a scope. Nothing writes one yet, and notes without
  a scope (every note today) verify exactly as before. A note whose scope is
  not full is now refused by default everywhere: `warden verify` exits 1 with
  `affected-scope` and names the scope (`affected: test[3/12 workspaces]`);
  `verify --range` fails the commit with reason `affected-scope`, and the
  commits its push span covers fail with the same reason instead of reading
  as `--no-verify` pushes; `--requirements` refuses it before comparing any
  contract; it conforms to no compliance profile (the `@1` definitions are
  unchanged); `attest --predicate vsa` reports it `FAILED` with
  `WARDEN_SOURCE_AFFECTED_*` levels, never `WARDEN_SOURCE_GATED`; and
  `reattest` carries the scope unchanged, so the relocated note stays refused.
  `why`, `axi verify` and the MCP `verify` tool show the scope. A scope this
  warden cannot read as full (an unknown kind, a newer selection version, a
  sparse checkout) counts as partial. The scope is inside the signature:
  deleting it or relabelling it `full` breaks the signature, and an older
  warden that pins a key refuses any scoped note for the same reason. An older
  warden verifying without a key would accept one, so upgrade verifiers first
  and pin a key wherever a verdict skips work. `warden why` also stopped
  calling the chain of an intact note `BROKEN` when the note was refused only
  for its kind (an external run) or its scope. See
  [monorepo mode](docs/monorepo.md#how-verifiers-treat-a-partial-record).

### Fixed

- **Signed dependency drift describes the commit's lockfiles.** Drift was
  found by walking the validation worktree, as the SBOM was before 0.36.0.
  Two things went wrong. First, a `package-lock.json` that a check generated
  and nobody committed was compared against the install and recorded in the
  note's signed `dependencies_drifted`, warning about a lockfile the commit
  does not contain. Second, a committed lockfile that a check rewrote was
  compared as rewritten: when the rewrite matched what was installed, the
  drift between the commit and the install was hidden. Drift now compares the
  `package-lock.json` files in the attested commit's tree, read from git
  objects, and nothing is recorded when the commit cannot be resolved.
  Lockfile paths in drift records now use `/` on Windows too, as the SBOM's
  already do.
- **The leftover sweep no longer mistakes a namesake machine for this one.**
  Since 0.38.0 a run removes the containers and `warden-wt-*` worktrees left
  by killed runs, identifying its own by the pid and host name recorded
  when they were created. Host names are not unique: every Mac that was never
  renamed is `MacBook-Pro.local`, and DHCP hands out the same names. Two such
  machines sharing a container engine (`DOCKER_HOST` pointing at a third box),
  or a repository on a shared volume, each read the other's pids as dead, so
  one machine's run could remove the other's running check container or
  worktree. The owner is now recorded as the pid and a random machine id,
  generated once and kept in warden's config directory beside the signing key
  (`machine-id`; `WARDEN_CONFIG_DIR` relocates both). Containers carry
  `de.klarlabs.warden.machine` instead of `de.klarlabs.warden.host`, and
  leftovers recorded the old way are never removed by the sweep: remove them
  by hand once, if any remain. When the id cannot be read or created, nothing
  is recorded and nothing is swept. A CI job that points `WARDEN_CONFIG_DIR`
  at a fresh directory each run gets a fresh id, so its leftovers are not
  removed by later jobs.

## [0.38.0] - 2026-10-20

A minor release that completes background feedback. The watcher now writes a
versioned status document that editors and agents read through
`warden feedback status` (JSON, SARIF or `file:line` problems) and the
read-only MCP `feedback_status` tool, and the reader says whether the results
still describe the worktree. `warden watch` now runs in repositories that use
container execution, both staged and live, and re-checks when the configured
image moves. A failing check can point at its problems through an opt-in
SARIF report (`diagnostics:`). Crashed runs no longer leave containers or
worktrees behind. The feedback document is advisory: the gate, `verify`,
notes and predictions never read it. `diagnostics:` is a new configuration
key, so upgrade every machine and CI runner before adding it.

### Added

- **Editors can read what the staged watcher saw.** The watcher's results
  existed only on its terminal: an editor had nothing to read, a failure
  scrolled away, and nothing said whether a pass still described the tree.
  `warden watch --staged` now writes a `warden.feedback/v1` document per
  worktree (state, the snapshot it checked, each step's status, the
  environment it ran in, findings, and when a saved prediction expires), and
  `warden feedback status --format json` prints it. The reader recomputes the
  staged tree, HEAD, branch and configuration itself and reports
  `freshness`: `current`, `stale_snapshot`, `producer_gone` (a watcher that
  crashed leaves "running" behind), `stale_environment` or `expired`. It never
  probes a container engine. The document is advisory and unsigned; the
  gate, `verify`, `attest` and notes never read it, and a test enforces that.
  One watcher writes per worktree: a second one exits 75 and names the pid
  holding the lock, and a crashed watcher's lock is taken over. See
  [background feedback](docs/background-feedback.md).
- **Editors and agents can show the staged watcher's results.** The
  document could only be printed as JSON, so an editor needed a plugin to turn
  it into diagnostics, and agents had no way to ask for it.
  `warden feedback status --format problems` prints
  `file:line: severity: [step/rule] message` lines for findings that name a
  location, and `warden: <step> failed: <summary>` for a failure that has
  none. Such a failure is also anchored to the line of `.warden.yaml` (or the
  `extends:` file) that declares its command, marked `config-anchor`; the
  JSON never gains that location. `--format sarif` exports a SARIF 2.1.0 log
  in which a finding warden has no location for keeps none, and a step the
  machine stopped is a notification, not a result. Both formats state
  freshness and withhold results that no longer describe the worktree
  (`stale_snapshot`, `stale_environment`, `producer_gone`), so an editor never
  shows old diagnostics as current. Agents read the same reader through the
  read-only MCP tool `feedback_status` and `warden axi feedback`. The docs
  give a VS Code problem matcher and a Vim `errorformat` for the format; see
  [background feedback](docs/background-feedback.md#editor-recipes).
- **A failing check can say where its problems are.** A failing shell check
  was one finding holding the tool's output, with no file and no line, so an
  editor could only show "lint failed". warden does not guess locations from
  prose. A check can now declare the SARIF 2.1.0 file its command writes,
  `diagnostics: { lint: out/lint.sarif }`, and when the check fails its
  results become findings with file, line, rule and severity, beside the
  command's output, in the gate output, the feedback document
  (`source: sarif`) and the `problems` and `sarif` formats. A passing check's
  report is never read: the exit status stays the only verdict and a pass
  stays eligible for a staged prediction. The path must be inside the
  repository with no symlink in any component (under container execution the
  container writes the mount, and warden reads on the host), the file must
  have been written by this run and be at most 4 MiB, and results located
  outside the repository are dropped. A report warden ignores is a note in
  the step summary, never a failure of its own. The key needs warden 0.38.0
  or later on every machine and CI runner that reads the configuration;
  older releases reject it. See
  [background feedback](docs/background-feedback.md#located-findings-from-a-sarif-report).
- **`warden watch` works in repositories that use container execution.** A
  repository with `execution.image` had no live feedback loop at all: plain
  `warden watch` refused the configuration ("watch runs in the live tree and
  does not support container execution"), and `--staged` only sees what is
  already staged. Live mode now checks the working tree as `git add -A` would
  stage it (unstaged edits and untracked files included, ignored files left
  out) in a disposable container worktree without host dependencies.
  The snapshot is computed from a private copy of the index, so the watcher
  never writes `.git/index` or takes `index.lock`, and a commit made during a
  check succeeds. Only read-only shell checks run (`lint`, `test` and custom
  commands; no agents, scanners or fixers), and live mode saves no prediction,
  applies no fix and writes no note. It writes the feedback document with
  `mode: live`, and `warden feedback status` recomputes the working-tree
  snapshot to judge freshness, in a temporary object store so reading never
  grows the repository. The watcher's polls write nothing; the snapshot is
  computed only when the files change, and stores changed and untracked
  contents as loose objects that `git gc` collects. `warden watch --once` now
  also works in this mode. Host-mode live watch is unchanged. See
  [background feedback](docs/background-feedback.md#live-mode).

### Fixed

- **`warden watch --staged` re-checks when the image moves.** A staged
  prediction is bound to the image ID its check ran under, but the watcher
  fingerprinted only the index and the configuration. Rebuilding or retagging
  the configured image (`docker build -t team-checks:local .`) left the last
  line reading "staged checks passed" for an image a commit would no longer
  run, and the next pre-commit missed the cache. The watcher now inspects the
  configured image at most every 15 s (`image inspect` only: no engine `info`,
  no pull, no container) and folds the runtime, image ID and platform into
  its snapshot, so a retag, a switch of runtime, or an engine coming back
  starts a new evaluation. A slow inspection keeps the previous answer rather
  than cancelling a running check.
- **The staged watcher shows what its checks ran in.** It prints the sampled
  environment when it starts and when it changes, and each finished step
  prints the runtime, image ID and platform it actually ran under.
- **The staged watcher yields to a gate run.** The watcher and a hook ran
  container checks at the same time. While a gate run in the same worktree
  is in progress, the watcher now cancels its own work, prints that it is
  paused, and evaluates again once the run ends. To make that visible, every
  non-interactive gate run, pre-commit included, now publishes on the
  `warden attach` socket (previously only pre-push did), and a second run no
  longer removes the socket of a run still in progress.
- **Snapshots no longer write into the git directory under a split
  index.** The feedback reader and the live watcher compute their trees from
  a private copy of the index. With `core.splitIndex=true` git still found
  the shared index for that copy, but saving the copy wrote a new
  `sharedindex.*` file into the repository's own git directory, beside the
  real index, so `warden feedback status` could write to the repository each
  time an editor asked. The copy is now saved unsplit, so every write stays
  in its temporary directory; the trees were already correct and are
  unchanged.
- **A swapped SARIF report can no longer hang a check.** warden checked the
  declared `diagnostics:` file was a regular file and then opened it. A
  process that replaced it with a FIFO in between made the open wait for a
  writer that never came, and the step, and the gate with it, hung. The
  report is now opened without blocking and refused unless what was opened
  is the same regular file that was checked.
- **A container that cannot be deleted no longer fails a passing check.**
  Apple's runtime deletes each check's container explicitly, within three
  seconds. On a heavily loaded machine the delete was killed at that limit,
  and a check whose command had passed was reported FAILED with
  `container cleanup failed: signal: killed`, a verdict about the machine
  dressed as one about the change. Deleting the container comes after the
  command has finished, so the verdict now comes from the command's exit
  status alone: a passing check passes and its summary says the container
  could not be deleted, and a failing check still fails, with the note beside
  its output. The delete is also given 15 seconds. It is not a blocker,
  because a blocker means the step could not run, and this one did.
- **A killed run's worktree is removed by the next run.** A run killed
  outright (SIGKILL, a CI timeout) left its disposable `warden-wt-*`
  worktree registered. The sweep that cleans those up kept every one whose
  directory was still on disk, because it could not tell a dead run's from a
  concurrent live one, and the temp directory survives until the OS reaps
  it, so `git worktree list` kept showing the dead run's worktree and pinning
  its HEAD. Each worktree now records the pid and host name of the process
  that created it, and the next run removes those whose creator on this
  machine has exited. A worktree created on another machine or by an older
  warden is still only pruned once its directory is gone.
- **A killed run's container is removed by the next run.** A watcher or
  hook killed outright (SIGKILL, a CI timeout) never removed the container
  its check was running in. Docker-compatible engines remove it once its
  command ends (`--rm`), but Apple's runtime removes containers in an
  explicit step the killed process never reaches, so each crash left one
  behind for good. Every container warden starts is now named
  `warden-<pid>-<nonce>` and labeled `de.klarlabs.warden.pid` and
  `de.klarlabs.warden.host`. `warden watch` removes, when it starts, the
  containers labeled with this machine's host name whose owning process has
  exited, and a gate run does the same in the background for the engine it
  selected. A container without the labels, one from another machine, and
  one whose owner is still running are never touched. Containers left by
  releases before this one carry no labels and are not removed.

## [0.37.0] - 2026-10-19

A minor release that completes compliance profiles. A profiled note now
records, inside its signature, the profile it was gated under, what each step
actually did, how agent steps were contained, how the approval gate was
answered, and which agents declared themselves. CI can require a minimum
profile on a commit or across a range, and the verdict is recomputed from
those observations, not from the profile's name. This release freezes
`permissive@1`, `standard@1` and `strict@1`. Repositories without `profile:`
write the same notes as before. Upgrade every verifier before adopting a
profile: an older warden reports a profiled note's signature as invalid.

### Added

- **Profiled notes record what happened, signed.** A note listed the steps the
  policy planned, so a review skipped for want of an agent, or a test served
  from the cache, read in the record exactly like one that ran, and a verifier
  had no way to tell. Under a `profile:`, the note now also carries the
  profile (name, version and the digest of the built-in definition), each
  step's observed outcome (`executed`, `cached`, `predicted` for a matching
  staged prediction, or `skipped`) with the agent warden invoked, and how the
  approval gate was answered (`tty`, `tui`, `auto`, or `none` when no decision
  was needed). All three are inside the signature and say only what warden
  observed; agent isolation (see Changed below) is not recorded in the note
  yet. `warden why`, MCP `verify` and `warden axi verify` show
  them, and `warden reattest` carries them unchanged. A repository without
  `profile:` writes exactly the note it wrote before. A warden older than this
  release reports a profiled note's signature as invalid, so a verifier that
  pins a key rejects it: upgrade verifiers before adopting a profile.
- **Profiled notes record each agent step's boundary, signed.** The runner
  observed whether an agent step ran in its own guarded clone, whether the
  tree guard found a change, and whether the agent saw only the allowlisted
  environment, but the note kept none of it, so a verifier could not tell an
  isolated review from one that ran in the attested worktree. A profiled
  note's `step_outcomes` now carries `isolated`, `tree_unchanged` and
  `env_allowlisted` for an agent step that executed, inside the signature,
  and only as observed: a field nobody observed is left out rather than
  written as `false`. `warden reattest` carries them, `warden why` and
  `warden axi verify` show them, and a note without a profile is unchanged.
- **CI can demand a minimum profile, checked from the evidence.** A
  profiled note named its profile, but nothing let CI require one, and the
  name alone proves nothing about what ran. `warden verify --min-profile
  <level> --key …` passes only when the trusted, commit-bound note records a
  profile identical to this warden's built-in definition (an unknown version
  or a different digest fails), ranked at least `<level>`, and its signed
  observations meet that level: each required pre-push step has an outcome
  that counts (strict: executed only, so cached and predicted results fail;
  standard also counts them; skipped never counts), under strict each
  required shell step has a Linux container record with network `none`
  (`--container-steps` alone accepts `network: bridge`), from standard up
  every agent step that ran was isolated with its tree unchanged (strict:
  and saw only the allowlisted environment), and from standard up no required
  approval was auto-approved, and under strict a note that records an agent
  declaration also records a notarized Agent Trace. A pass prints what was
  checked. For a single commit the flag needs an explicit `--key`.
  A version 2 requirements file (`{"version":2,"profile":{"min":"strict"}}`,
  `steps` optional) demands the same from protected policy; version 1 files
  are unchanged, and an older warden refuses version 2, so CI runs its checks.
  The `warden-verify` and `warden-gate` actions and the GitLab component gain
  a `min-profile` input.
- **The range gate enforces the base ref's profile.** `verify
  --range` checked provenance but not profiles, so a pull request could be
  gated under `permissive`, or lower `profile:` in its own head, and still
  pass a gate on a `strict` branch. The range gate now reads `profile:` from
  the base ref's `.warden.yaml` (through `extends:`, as it reads
  `trusted_keys`) and requires every noted commit to conform to it, judged
  from each note's signed observations exactly as `--min-profile` judges one
  commit. `--min-profile` is accepted with `--range` and adds a minimum; it
  cannot lower the base's. Trust comes from `--key` or the base roster; with
  a profile and neither, every noted commit fails and says why. A span is
  covered only by a conforming note. A forge-accepted commit has no record to
  recompute: it stays accepted and is marked `profile_unchecked`. A base
  config that does not load fails the gate, in keyed mode too. Failing
  commits report reason `profile` with `profile_failures`; `--json`, MCP
  `verify_range` (new `min_profile` input) and `warden axi verify-range` (new
  `--min-profile`) list the enforced profiles and their source. Until a base
  names a profile, nothing changes. The `warden-gate` action's `min-profile`
  input now forwards to the range gate instead of failing it.

- **Agent declarations are bound into profiled notes, and strict requires an
  Agent Trace for them**. An agent's own declaration that it took
  part, the `Co-Authored-By` trailer Claude Code writes or the marker a harness
  sets for the commands it starts, never reached the record, so strict could
  not ask more of an agent-written change than of any other. Under a
  `profile:`, the note now lists, signed, each matching trailer on the
  attested commits (the pushed span, merges included) and each matching
  marker in the gate's environment, from a built-in table of entries the
  tools document: Claude Code's trailers and `CLAUDE_CODE_CHILD_SESSION` /
  `CLAUDE_CODE_REMOTE`, and Gemini CLI's `GEMINI_CLI`. Under `strict`, a
  declared agent with no notarized Agent Trace fails the push with exit 1,
  before any step runs, and nothing is published; `strict@1`'s digest
  changes accordingly. Declarations only tighten: nothing is recorded when
  none matched, and no surface ever reports a change as written by a person.
  `warden why` shows an `authorship:` line on profiled notes. A repository
  without `profile:` writes exactly the note it wrote before.

### Changed

- **`standard@1` and `strict@1` are final.** In 0.36.0 the definitions were a
  preview and this release added floors to them, so their digests differ from
  0.36.0's. From this release on a published definition never changes: a
  stricter level ships as `@2` and a repository adopts it by naming it.
- **Under a compliance profile, an agent can no longer approve its own run.**
  The MCP `run_trigger` tool and `warden axi run-trigger` answered the approval
  gate themselves, as `warden-auto`, because no person sits at a prompt there.
  So a rule with `require_approval: true` was met by the same agent that
  started the run: the branch was pushed and noted as if someone had approved
  it. Under `standard` and `strict` these surfaces no longer answer the gate. A
  run they start that needs approval (a rule's `require_approval`, or a
  high-severity finding) ends with the new outcome `needs_approval`, pushes
  nothing and writes no note, and its message tells the agent that a person
  must approve it by running `git push` from an interactive terminal.
  `axi run-trigger` reports the outcome in its output,
  as it does for a failed run; the CLI hook path exits 1. `permissive` and
  repositories without a profile still auto-approve on these surfaces. This
  extends `standard@1` and `strict@1` while the definitions are still in
  preview, so their digests change.

- **Compliance profiles enforce boundaries around agent steps.** Under
  `standard` or `strict`, an agent step could still do everything it could do
  without a profile. With no agent configured, `review` passed as skipped, so a
  profile that required it accepted a gate where no review ran. A `review`
  that ran on its own, or whose clone could not be made, ran in the worktree
  whose HEAD becomes the attested commit. An agent that amended that commit
  changed what was noted and pushed. The agent CLI also received warden's
  whole environment, including cloud credentials and forge tokens. This
  release adds these floors to the preview definitions, so `standard@1` and
  `strict@1` get stricter on upgrade, as the preview note allows:
  - standard and strict: an agent step with no agent or command fails with
    exit 78. The message names the profile and says to set `agent: claude`,
    set `agent: codex`, or assign an agent with a rule.
  - standard and strict: every agent step runs in its own disposable clone.
    If the clone cannot be made, the step fails instead of falling back. HEAD,
    the index tree and the tracked files of the clone and of the validated
    worktree are compared before and after the step. Any change fails the
    run, and no note is written. Untracked output is allowed. Under standard,
    a step whose writes the config keeps (`writes:`, `auto_fix`) is not
    isolated, because isolating it would discard writes the config allowed.
  - strict: an agent step sees only `PATH`, `HOME`, `USER`, `LOGNAME`, `LANG`,
    `LC_*`, `TERM`, `TMPDIR`, `SHELL` and the variables its preset's CLI
    documents for credentials and configuration (claude: `ANTHROPIC_API_KEY`,
    `ANTHROPIC_AUTH_TOKEN`, `ANTHROPIC_BASE_URL`, `CLAUDE_CODE_OAUTH_TOKEN`,
    `CLAUDE_CONFIG_DIR`; codex: `CODEX_HOME`, `CODEX_API_KEY`,
    `CODEX_ACCESS_TOKEN`, `CODEX_CA_CERTIFICATE`, `SSL_CERT_FILE`). Codex does
    not read `OPENAI_API_KEY` by a fixed name, so that variable is not passed
    either. Bedrock, Vertex and Foundry routing need ambient cloud credentials
    and are not supported under strict yet. On Windows, names match
    regardless of case, and the agent also keeps `SystemRoot`, `windir`,
    `ComSpec`, `PATHEXT`, `TEMP`, `TMP`, `USERPROFILE`, `HOMEDRIVE`,
    `HOMEPATH`, `APPDATA`, `LOCALAPPDATA` and `USERNAME`, which a Windows
    process needs to start and to find its configuration.
  - strict: an agent that is not a bundled preset, named in `agent:` or in a
    rule's `then.agent`, is a load error. Overriding a preset's command with
    `agent_commands` is still allowed.

  Agent steps under a profile now report whether they were isolated, whether
  the tree was unchanged and whether the environment was allowlisted. That
  report is on the step result only: it is not in the signed note yet. Without
  a profile, and under `permissive`, nothing changes: no clone, no guard, the
  full environment, and an advisory skip. The pinned digests of `standard@1`
  and `strict@1` change.

### Fixed

- **A shell step with no command, and a rebase with nothing to rebase onto, say
  they were skipped.** Both passed without doing anything and were reported as
  steps that ran, for example `gate passed (lint, test)` when no test command
  was configured. They are now marked skipped with the reason, like an agent
  step with no agent, in the run output and on every surface that shows step
  outcomes. The verdict is unchanged, and an unprofiled note is unchanged. A
  skipped shell step is no longer written to the step cache.

- **`git push` can answer the approval gate.** A rule with
  `require_approval: true` could not be approved from `git push` at all: git
  gives the pre-push hook its ref list on stdin, so warden saw no terminal,
  showed no prompt, and declined every time, printing "Approve at a terminal or
  via `warden axi`". The only way through was the agent surface, which a
  profile now closes. warden now asks on the controlling terminal
  (`/dev/tty`), as git hooks conventionally do. With no controlling terminal
  (CI, launchd, a process an agent starts without one) it declines as before,
  and an unanswered prompt declines after five minutes, so a terminal nobody
  watches cannot hold the push open. Windows keeps the old behavior. A
  terminal answering is not proof that a person did: an agent driving a
  pseudo-terminal can answer, as ADR 0007 states.
- **A note with a broken signature no longer verifies without a key.**
  `warden verify` and `warden verify --range` with no pinned key and no
  `--require-signed` accepted a note on its evidence chain alone, so a note that
  carried a signature which no longer verified still exited 0, printing
  "signature INVALID" next to a pass. An unsigned note is still accepted that
  way (pinning a key is what makes provenance trusted), but a signature that is
  present and fails means the note was edited after it was signed, and it now
  fails in both: single-commit verify refuses it, and the range gate reports it
  as a broken chain.


## [0.36.0] - 2026-10-19

A minor release. `extends:` now applies settings a child config used to have
silently ignored, Podman and nerdctl actually run checks, and the compliance
profile reader arrives as a preview. Two changes are visible to scripts: a
pass line that includes a skipped or cached step separates steps with `; `,
and live `warden watch` waits for two agreeing samples before its first run.

### Added

- **Compliance profiles, the reader.** A repository where agents commit had no
  single setting that said "these checks always run, in a container, and no
  child config can weaken that". Each part was a separate key, and `extends:` or
  a rule could lower any of them without a trace. The new `profile:` key selects
  a built-in level: `permissive`, `standard` or `strict` (a bare name always
  means version 1; `strict@1` also works). The level's defaults become the
  lowest layer under the extends chain: standard and strict turn on
  `signing.required` and a 10-minute timeout for agent steps, and strict
  defaults `execution.network` to `none`. Its floors are then checked against
  the merged config. Missing required steps, a rule that skips one, a required
  shell step with no command, and under strict host execution, a network other
  than `none`, auto-fix or kept writes on an agent step, or an agent timeout of
  `"0"` all fail the load, before anything runs. The error names each field and
  the file that set it. A child that names a lower profile than it inherits is
  a load error naming both files. Under a profile, the top-level `agent:` now
  applies to `intent`, `review` and `document` when it names a bundled preset;
  without one it stays inert, as before. `warden policy explain`, MCP
  `policy_explain` and `axi policy-explain` show the profile, its digest and
  each floor. Nothing new is written to notes yet, and a repository without
  `profile:` loads, resolves and writes notes exactly as before. Older wardens
  reject the key, so upgrade every reader to this release before committing
  it. Agent isolation, the agent environment, approval, signed profile records
  and `verify --min-profile` come in later releases. Profiles are a preview
  until then: the levels gain floors as those parts land, and `@1` freezes in
  the release that first signs the profile into notes. See
  [Compliance profiles](docs/agent-profiles.md) and
  [ADR 0007](docs/adr/0007-agent-compliance-profiles.md).
- **An unknown config key says it may need a newer warden.** A config written
  for a newer release failed on an older one with a bare `field X not found in
  type domain.Config`. The error now adds a hint naming the running version.
  Every future key benefits.

- **GitLab CI gets the provenance handshake.** GitLab users had no counterpart
  to the `warden-verify` action. `templates/verify.yml` is a GitLab CI/CD
  component. It adds a `warden-verify` job that checks the checked-out commit
  for a signed, commit-bound note from a pinned key, and optionally for
  execution requirements. The job fetches `refs/notes/warden` into GitLab's
  shallow, detached clone itself, and replaces any notes left in a reused build
  directory. The verdict is the job's exit status plus a `warden-verify.env`
  dotenv artifact. A `.warden-skip-if-verified` helper lets downstream jobs exit
  early on a validated commit. It reads the artifact file, not the variable,
  because a pipeline variable can override a dotenv value. With
  `on-unverified: fail` (the default) the pipeline fails instead. A missing key,
  note or signature, an untrusted signer, or a note bound to another commit
  never validates. The job installs an exact warden release only after checking
  a pinned cosign digest, warden's keyless release signature over
  `checksums.txt`, and the archive digest. Inputs go into the script as written,
  so a pipeline variable cannot replace a pinned key. Use it today with
  `include: remote:` pinned to a release. No GitLab catalog project mirrors it
  yet, so `include: component:` does not resolve. It was tested by running its
  scripts against real signed notes, not on a GitLab instance. See
  [GitLab CI](docs/gitlab-ci.md). (#287)

### Changed

- **Podman and nerdctl are live-tested.** CI runs the container integration
  test and golden-fleet container scenarios against rootless Podman and
  rootless nerdctl as well as Docker. Each run checks that host environment
  does not leak in, that `network: none` leaves no route, the recorded image
  identity, and that the check's output lands in the worktree owned by the
  invoking user. (#286)

### Fixed

- **A repo that extends a base config now gets its own `signing`, `forge`,
  `agent_trace`, `status` and `push` settings.** The `extends:` merge never
  copied these five blocks from the child, so a repo that wrote
  `signing: { required: true }` on top of an org base still wrote unsigned
  notes and pushed. The setting read correctly in the file and did nothing.
  The same was true of `forge.accept_authored`, `agent_trace`,
  `status.enabled` and `push.force`: the base's value, or the default, always
  won. These blocks now merge field by field, with the child winning, like
  `execution` and `security_scan` do. Two exceptions: `signing.required` and
  `agent_trace.required` only ratchet up, so a child cannot switch off a
  requirement the base set. `forge.accept_authored` and `status.enabled`
  follow the child both ways, so an explicit `false` now overrides a base's
  `true`. A test now fails when a new config field is added without a merge
  rule.

  **Behavior change for `extends:` users:** child settings in these blocks
  that were silently ignored now take effect. A repo that set
  `signing.required: true` will refuse to write an unsigned note, and a repo
  that set `push.force: never` will stop rewriting rebased branches. Repos
  without `extends:` are unaffected.
- **Podman and nerdctl container execution works.** Both engines shipped in
  0.34.0 with argument tests only, and neither could run a check. Podman prints
  image IDs without the `sha256:` prefix, so every inspection was rejected.
  nerdctl cannot run a config ID at all. warden now runs nerdctl's target
  digest, after checking during discovery that it resolves to the recorded
  config ID for the selected platform. The record is unchanged: it still
  carries the config ID. (#286)
- **Rootless engines can write the worktree.** Rootless Docker and nerdctl map
  only container root to the invoking user, so a check running as the host UID
  could not write the worktree. warden reads the engine's user-namespace mode
  before selecting it and runs those checks as container root, which is the
  invoking user on the host, with capabilities still dropped. Podman uses
  `keep-id` only when rootless. An engine whose mode cannot be read is not
  selected. (#286)
- **`warden watch` checks edits saved during a run.** The live loop ran the
  checks and only then took the tree's fingerprint, so a file saved while a
  check was running became the new baseline and was never checked; the last
  result on screen described a tree that no longer existed. Live mode now
  uses the staged watcher's loop: a snapshot is checked once two samples
  agree, a change mid-run cancels the stale run (printed as superseded) and
  checks the new tree. The tree is compared by content, so a check that
  rewrites a file with identical bytes does not retrigger itself, and
  directories holding a `.git` file (nested linked worktrees, submodules) are
  no longer walked.
- **`warden watch --staged` retries when the machine, not the change, fails.**
  A stopped container engine, or a step that could not run because of a held
  lock or a missing toolchain, was recorded as that snapshot's result, so
  starting Docker changed nothing until the index changed. Such runs now
  report `blocked` and are retried with backoff (5 s doubling to 60 s), and
  `--once` exits 78 or 75 for them like `warden run`.
- **Nothing staged means nothing to check.** After a commit the staged watcher
  ran a full container evaluation of an empty diff. It now prints "nothing
  staged; no checks run" and waits.
- **The watcher stays out of Git's way.** Every Git process it starts carries
  `GIT_OPTIONAL_LOCKS=0`, so a background check never takes `index.lock` from
  a concurrent `git commit`. Staged polling stats the index, `HEAD`, the
  current ref and `.warden.yaml`, and re-reads the index and configuration
  only when one changed (and at least every 5 s), instead of reading the whole
  index and starting three Git processes every 400 ms.
- **A skipped agent step no longer reads as one that ran.** With `review` (or
  `intent`, `document`) in the policy and no agent configured, the step passes
  without examining anything, and every surface said so as "passed": the push
  line read `gate passed (lint, review)`, the PR comment counted it among the
  steps run, the commit status and notification named it, and MCP/axi reported a
  plain `pass`. Host cache hits were likewise indistinguishable from steps that
  executed. Results now carry an outcome — executed, cached or skipped — and the
  run output, TUI, `warden attach`, `warden watch --staged`, notifications,
  commit status, PR comment and MCP/axi results name it:
  `gate passed (lint; review: skipped, no agent configured)`. MCP steps gain
  `outcome`/`outcome_reason`, and run summaries gain `step_outcomes`. `warden
  why` reads only the note, which does not record outcomes yet, and now says
  so. Verdicts and exit codes are unchanged, and so is the signed note: the
  outcome is kept out of the record and the evidence chain. A skipped pass is
  also no longer written to the step cache, where the next run would have
  replayed it as "cached".
- **Path rules see renamed and oddly named files.** The changed-path set came
  from `git diff` in its default form, which reports a moved file as
  `old/{a => b}/f` (or, for staged changes, only its new name) and C-quotes a
  path with non-ASCII characters. Neither is a path, so a `match.paths` rule
  for the directory a file moved out of, or for a file with an accented name,
  did not fire, and `WARDEN_CHANGED_FILES` listed strings no step could open.
  Changed paths are now read NUL-separated with rename detection off: a rename
  lists both the old and the new path, and every name arrives as written.
- **The signed SBOM lists only what the commit contains.** Dependency
  lockfiles were found by walking the validation worktree, so a lockfile a
  check generated and nobody committed, or a committed one a check rewrote,
  went into the note's signed `dependencies` as if the commit carried it.
  Lockfiles are now read from the attested commit's tree, with each digest
  taken over the committed content. Symlinked lockfiles are no longer listed,
  since the commit holds a link rather than the file.


## [0.35.0] - 2026-10-18

A minor release: `warden init` and `warden hooks enable` now refuse a
repository whose Git hook directory points somewhere else, which used to
succeed and leave the gate silently unarmed.

### Added

- **`warden import` bridges Husky.** A root `.husky/pre-commit` script used to
  be ignored, so adopting warden could drop checks that lived only in the hook.
  Import now keeps it as its own step beside the inferred commands. The step
  runs the script in warden's staged worktree, with local Node binaries on
  `PATH`, a fail-fast shell and Husky enabled. It is scheduled as a writer, and
  a script that changes tracked files or the index is rejected: checking
  rewritten files must not approve the original staged snapshot. Only the root
  `pre-commit` hook is imported; hooks that need remote-ref input or a commit
  message still need explicit configuration. (#282)

### Changed

- **Hook activation is verified, not assumed.** warden asks Git for the
  effective hook directory before `init` or `hooks enable`. A
  `core.hooksPath` that points elsewhere (Husky sets one) now fails before any
  shim, configuration or adoption point is written, and `warden status`
  reports shims Git cannot see as inactive. Selecting the normal directory
  explicitly is accepted. warden never changes Git configuration itself.
  Linked worktrees install, inspect, repin and remove shims in Git's shared
  hook directory. (#282)

### Fixed

- **Nox remediation cleanup works.** Every scheduled run had failed closing
  superseded PRs with `403 Forbidden`, because the request carried no
  `User-Agent`. It now sends one, and an API failure includes the start of
  GitHub's answer. (#283)

### Security

- `golang.org/x/crypto` v0.57.0, `golang.org/x/net` v0.60.0, with `x/sys`
  v0.48.0 and `x/text` v0.42.0, redone with signed provenance from the bot's
  #280. (#284)

## [0.34.0] - 2026-10-17

### Added

- **Container execution (opt-in).** Configure an execution image and warden
  finds Apple container, Docker, Podman or nerdctl, or uses the runtime you
  name. Checks run in disposable worktrees with networking off by default, and
  the inspected image identity is recorded in provenance. Without an image,
  checks run on the host as before. Explicit runtime selection fails closed.
  See `docs/container-execution.md`. (#281)
- **Signed execution contracts.** Fresh container checks bind their command,
  effective configuration, Git tree, dependency inputs and observed
  environment into signed provenance. `warden verify --requirements` checks
  that evidence against a consumer policy, and `--container-steps` can require
  container execution for named steps. See `docs/execution-contracts.md`.
  (#281)
- **Predictive staged validation.** With `predictive_cache` on, `warden watch
  --staged` checks staged snapshots in the background, and pre-commit can
  reuse a recent signed, exact-match prediction. Predictions publish no notes
  and never stand in for fresh pre-push checks. See
  `docs/predictive-cache.md`. (#281)

### Changed

- The GitHub verification action requires an explicit trusted-key pin before
  it reports validated evidence. (#281)

## [0.33.1] - 2026-10-03

### Fixed

- **Incomplete provenance is reported.** A passing run could leave a commit's
  note missing or unpublished and still report success. Results in the CLI,
  axi and MCP now say whether the note is `missing`, `local` or `published`
  and whether warden pushed the branch; exit code 4 marks incomplete
  publication and stops pending pushes and success statuses. (#277)
- **Signing happens before the branch is published.** A signing failure could
  occur after the branch had already been pushed while the result said
  nothing was. warden now signs the commit-bound evidence first. (#278)
- **Audit gaps closed.** A run refuses dirty tracked or index state; the hook's
  ref and SHA must match the checked-out branch; multi-branch and renaming
  pushes fail with instructions; carried external evidence can no longer
  become trusted local validation; re-attestation publication errors
  propagate. (#279)
- Windows amd64 and arm64 compile in CI, so a Unix-only file can no longer
  break the release build. (#277)

## [0.33.0] - 2026-09-15

A minor release rather than a patch: `warden init` no longer moves the adoption
point on a repository that has already adopted warden, and anything that relied
on it doing so needs the new `--re-adopt` flag.

Both fixes are the same shape, which is the shape this project keeps
rediscovering — a command that did more than it was asked to, quietly. One
rewrote a file it had no reason to touch. The other narrowed a security audit
and reported success in the same words either way.

### Changed

- **`warden init` keeps an existing adoption point.** It used to re-record the
  point at HEAD every single time it ran, including on a repository that had
  already adopted warden, and printed the same success line either way. Every
  commit between the old point and HEAD then dropped out of `warden doctor`'s
  range — not reported as unverified, reported as *not existing*, with the
  audit still reading green.

  Re-running a setup step is an ordinary thing for a person to do: an
  idempotent-looking line in a `make install-hooks` target, a README that says
  "run `warden init`" being followed twice. The effect was to launder un-gated
  history out of the audit.

  This matters more than the usual idempotency complaint because the adoption
  point *is* the claim "from here on, this history was gated". Advancing it
  silently converts "these commits were never gated" into "there are no such
  commits". Same family as the scanner drift in #88 and the unparseable note in
  #195: a guarantee that quietly stops covering something while still reading
  as green.

  `init` now re-arms the hooks, keeps the point, and says which one it kept.
  (#270)

### Added

- **`warden init --re-adopt`** moves the adoption point deliberately, and says
  what it cost:

  ```
  adoption point MOVED 7989935c1ff0 -> 9e3440d7ecb5.
    2 commit(s) are no longer in `warden doctor`'s audit range.
  ```

  The count is the reason the flag is explicit rather than the default. It is
  taken before the write — the only moment both points are known — and a count
  that cannot be taken stays zero rather than being guessed at. Re-adopting a
  repository already at HEAD is not reported as a move: announcing commits
  leaving the audit when none did is the same over-claim in the other
  direction. (#270)

### Fixed

- **`warden hooks enable` no longer reflows a config it does not need to
  change.** Blank separator lines dropped, flow-mapping spacing collapsed —
  for a toggle that was already in the requested position. This is #134, fixed
  in 0.20.4, back in 0.31.1.

  Not because anyone reverted the fix. 0.20.4's no-op check lives *inside* the
  byte-splice fast path, and the splice deliberately bails on flow style, where
  both hook values share a line and the first edit invalidates the second's
  column. So a config written `hooks: { pre_commit: true, pre_push: true }`
  fell through to the node encoder — which round-trips comments but not blank
  lines or intra-line spacing — and was reformatted for a write that was never
  needed.

  The pre-existing no-op test used *block* style, which the splice handles, so
  it passed throughout. A test written from the same mental model as the code
  cannot catch a wrong mental model.

  The comparison now runs before the choice of write path, so it applies
  however the file is formatted. It reads what the file itself declares rather
  than what `Load()` resolves: `Load` follows `extends`, and a hook enabled by
  a base is not this file's setting — treating it as this file's would skip the
  local write that overrides it, which is a toggle silently not applied and
  strictly worse than the churn being fixed. (#269)

### Security

- **grpc 1.83.0 → 1.83.2**, for GHSA-vp52-pcj8-j9qc (heap memory exhaustion via
  HTTP/2 DATA frame fragmentation) and GHSA-2v4p-qf9q-27wj (xDS server crash on
  a request missing both `:authority` and `Host`). grpc is an indirect
  dependency and reachability could not be established either way, which is an
  argument for waiving only if "could not prove reachable" is read as "not
  reachable". The fix was a patch release. Carries golang.org/x/net
  0.57.0 → 0.58.0.

## [0.32.2] - 2026-08-29

A step that failed without saying anything, and a document whose last
paragraph would have blocked every pull request in a repository that followed
it.

### Fixed

- **A step that fails silently now says so.** A command that failed without
  writing to either stream produced a finding with an empty message, an empty
  location and no rule. It printed as

  ```
      [high]
    warden: step lint failed
  ```

  which names neither what failed nor why: the commit is refused and the
  developer is given nothing to begin from.

  Seen for real — golangci-lint lost a race for its machine-global lock and
  exited without touching stdout or stderr. The contention path already
  handled the case where the tool *says* it is blocked; this is the case where
  it says nothing. The finding now carries the exit status, which is the one
  fact available when the command was silent (137 says it was killed, 3 says
  it ran and disagreed), a rule of `step/no-output`, and a why naming the
  likely causes: killed by a timeout or the OOM killer, a lost lock race, or a
  refusal to start. A command that *did* print keeps its own words.

### Documentation

- **"Publishing the gate verdict where CI cannot run" had no safe way to stop
  using it.** The closing section said the Action "posts the same check under
  the same name", so `status.enabled` could be dropped without touching branch
  protection. It does not: the Action posts `Warden provenance`, warden posts
  `warden/gate`, and the section directly above is the record of why those had
  to differ — GitHub holds a commit status and a check run as separate
  entries, which is what made a shared name fail the first time.

  Followed, that advice leaves `warden/gate` required with nothing left to
  publish it: every pull request blocked permanently, every other check green,
  nothing on the page naming what is missing. It is replaced by four steps in
  the order that never leaves a required check unpostable — restore the
  Actions checks, prove they actually run, drop `warden/gate` from the
  required list, and only then stop posting it. A forward reference further up
  promised a cleanup section that was never written; it now points at one.

## [0.32.1] - 2026-08-29

One fix, in the npm wrapper: the message a user sees when the platform binary is
missing. It gave the same text for a platform warden does not build for and a
platform it does build for whose package simply is not installed — two failures
with opposite fixes, and the second reported as the first sends people to build
from source to solve what `npm install` fixes.

### Fixed

- **The npm wrapper no longer blames your platform for an install problem.**
  When the platform binary was missing it gave one message for two failures
  with opposite fixes: a platform warden genuinely does not build for (install
  another way) and a platform it *does* build for whose package simply is not
  installed (reinstall). The second was reported as the first, sending people to
  build from source to solve something `npm install` fixes.

  It now distinguishes them by reading its own `optionalDependencies`, which
  lists every platform published for that release — no network call needed. When
  it cannot tell, because the manifest is missing or malformed, it makes the
  weaker claim rather than guessing.

  This is not hypothetical: npm propagates a publish to the packument on its own
  schedule, and warden's last two releases each had exactly one platform package
  (`win32-x64`, published last) resolve **90 seconds to five minutes** after the
  wrapper did. Anyone installing in that window gets the wrapper with its
  optional dependency silently skipped.

  The wrapper had no tests at all despite being the entry point for every `npx`
  user; it has four now.

## [0.32.0] - 2026-08-29

A minor release rather than a patch: `warden attest --predicate vsa` gains a
field, so anything parsing that output sees something new.

Both changes come from reading warden against SLSA v1.2, which added a **Source
Track** — branch protection, review requirements, revision provenance. That is
warden's subject matter, and warden turns out to sit next to it rather than
inside it. The VSA now carries the refs a commit was reachable from, and the
documentation says plainly what the statement does *not* claim, which was the
part most likely to be misread.

### Added

- **The VSA names the refs that pointed at the commit.** SLSA's Verification
  Summary Attestation asks producers to set `subject.annotations.source_refs`,
  and tells consumers to check that an allowed branch appears in it — it is what
  stops a revision being presented under a ref it was never on. `warden attest
  --predicate vsa` now emits it: local branches, tags and remote-tracking refs
  that point at the commit, fully qualified and sorted.

  A commit with no refs on it — every commit in the middle of a branch — emits
  no annotation at all, rather than an empty list. `source_refs: []` would assert
  "warden looked and found none", which is a stronger claim than staying silent.
  These are refs as *this repository* names them at attest time, so a consumer
  must not read `refs/heads/main` as proof the commit is on main upstream; a
  local branch name is chosen by whoever holds the checkout. It narrows what a
  consumer must consider, it does not settle it.

### Documentation

- **The README no longer implies warden's VSA carries a SLSA level.** Its
  explanation of `verifiedLevels` reasoned only about *build* levels, which was
  accurate but stopped short: a reader could reasonably conclude the statement
  works as a source attestation with SLSA tooling. It does not — conformant
  consumers must ignore unrecognized levels, so all three of warden's are
  ignored and none remains.

  The section now says so directly, points integrators at `verificationResult`
  as the field that survives, describes the output as a VSA-*shaped* statement
  rather than a conformant Source VSA, and links [ADR
  0004](docs/adr/0004-slsa-source-track-and-verified-levels.md). It also
  documents the new `source_refs` annotation, including the part a consumer
  most needs to know: those are refs as *your* repository names them, so
  `refs/heads/main` is not proof the commit is on main upstream.

- **ADR 0004 records what warden claims in `verifiedLevels`, and what it
  refuses to.** SLSA v1.2 added a Source Track — branch protection, review
  requirements, revision provenance — which is warden's actual subject matter.
  The existing code comment reasoned only about *build* levels, so it did not
  answer whether warden should claim `SLSA_SOURCE_LEVEL_n`.

  It should not, and the ADR says why: the spec assigns every source level to
  the SCS, and warden is a client-side hook, not the system that owns the
  branch. The accepted consequence is now written down rather than incidental —
  because consumers MUST ignore unrecognized levels, a conformant reader treats
  warden's VSA as asserting no level at all, and should read
  `verificationResult` instead. The ADR also records why `warden evidence`'s
  branch-protection data does not close the gap: Source L3 asks for
  *contemporaneous* evidence, and reading protection now says nothing about what
  it was when the revision was merged.

## [0.31.1] - 2026-08-27

A release-pipeline release. Nothing in warden's own behaviour changes; what
changes is that a release can now fail early and legibly instead of late and
half-published, and that its four channels are built from one toolchain.

0.31.0 shipped its binaries, checksums and cosign bundle with no SBOMs at all,
because goreleaser pushes the Homebrew cask AFTER publishing the release and
that push was rejected. Everything here follows from pulling that thread — and
one of the fixes along the way was itself wrong, pointed the release at a secret
that does not exist, and was caught by the check added two commits earlier.

### Changed

- **Dependencies refreshed.** `axi` 1.4.0 → 1.5.0, `fortify` 1.8.1 → 1.10.0,
  `mcp` 1.24.0 → 1.27.0, `statekit` 1.13.2 → 1.14.0, `golang.org/x/crypto`
  0.54.0 → 0.55.0, and `golang.org/x/text` 0.40.0 → 0.41.0 transitively.

  The `go` and `toolchain` directives are deliberately unchanged: raising them
  turns every Lint job red until golangci-lint is bumped in the same commit, and
  that coupling is not worth carrying for a routine refresh.

  Verified beyond the test suite, because a library bump can pass every unit
  test and still break the wiring that composes it: the rebuilt binary was
  exercised across `version`, `status`, `verify`, `axi` and `steps`, and the MCP
  server — the largest jump at three minor versions — was driven over stdio
  through `initialize` and `tools/list`, returning all ten tools.

  `govulncheck` is unchanged at 0 vulnerabilities affecting warden. The one
  advisory against a required module, GO-2026-5932, is `x/crypto/openpgp` being
  unmaintained; it has no fix, and warden does not call it — commit signatures
  go through git and gpg.

### Added

- **`Tap credential check` — verify the Homebrew credential without cutting a
  release.** The inline guard added alongside it only runs *during* a release,
  which left "does this credential actually work?" answerable only by
  publishing something. This workflow answers it on demand: dispatch it before a
  release, after rotating the token, or after changing which repositories an org
  secret is shared with.

  It reports the distinct faults separately — empty (a name or access-list
  problem, since an undefined secret expands to an empty string), 401, 403, 404
  — and then asks GitHub explicitly whether the credential can **push**. Being
  able to read the tap repo does not imply being able to write to it, and
  goreleaser needs to write; checking only reachability would let a read-only
  token pass and still fail the cask push. It holds `contents: read` and
  publishes nothing.

### Fixed

- **npm artifacts and GitHub/Homebrew artifacts are now built by the same
  goreleaser.** The release job pinned `2.16.0`, under a comment explaining that
  a release is the artifact most needing to be reproducible from what the file
  says. The npm job, a hundred lines below, used `~> v2` — so for any given tag,
  the binaries npm users install were built by whichever 2.x happened to be
  newest that day, while the GitHub release and Homebrew cask for that same tag
  came from the pinned one. One version, two builders, and nothing in the
  release notes would show it.

  Both jobs now pin `2.16.0`, and a regression test requires every
  `goreleaser-action` step to declare an exact version and requires those
  versions to agree with each other. Found by running a snapshot build to
  validate the release path without publishing — the pipeline repairs made since
  0.31.0 had all been merged but never exercised together.

- **The tap guard's error messages no longer trip the security scanner.** Two
  nox rules matched the new step's *error text* rather than its behaviour:
  SEC-163 read the secret's name as a high-entropy hex string, and IAC-314 read
  a quoted English sentence explaining what a 403 means as a permission the
  workflow grants. Both are false positives on prose — but SARIF is not
  baseline-filtered, so they arrived as PR review threads and blocked the merge
  under `required_conversation_resolution`, with every check green and no red
  tick to explain it.

  The messages are reworded to say the same things without the matched tokens,
  which fixes the cause rather than dismissing the symptom each time a line
  number shifts. Verified by scanning before and after: the two prose findings
  are gone and the file's genuine write-permission declarations are still
  flagged, so this narrows the scanner's noise without narrowing its reach.

- **The tap credential is now asserted before a release can half-ship.**
  goreleaser reaches the Homebrew tap push only at the END of a release, after
  the binaries are built, signed and uploaded, so a bad tap credential fails a
  release that has already published — which is how v0.31.0 shipped without its
  SBOMs. A **Check the tap credential** step now runs *before* goreleaser
  publishes anything, reporting empty, 401, 403 and 404 as the different faults
  they are, so a release that cannot finish is abandoned while abandoning it is
  still cheap. A regression test pins the guard's position and its branches.

  The v0.31.0 failure itself was an expired token, and rotating it fixed it.
  During this work that was re-diagnosed as a secret-name mismatch, and both
  workflows were briefly pointed at a name that does not exist — which broke
  the release path rather than repairing it, until the probe below caught it.
  The account here is the corrected one: there is exactly one tap secret,
  `HOMEBREW_TAP_TOKEN`, and it is the one the workflows read.

  The general mechanism that made the wrong story plausible is real and worth
  keeping in mind: an undefined secret expands to the empty string rather than
  failing, so **401** means no credential was presented (a name or access-list
  problem) while **403** means one was presented and refused. What was missing
  was the check that distinguishes them —
  `GET /repos/{owner}/{repo}/actions/organization-secrets` lists the org secrets
  available to a repository and needs only repo admin.

- **Re-driving a release no longer reports failure for work already done.** npm
  versions are immutable, so the documented recovery path — `workflow_dispatch`
  against the tag, used whenever a later channel fails — always died with "You
  cannot publish over the previously published versions". The v0.31.0 re-drive
  is the worked example: it repaired the Homebrew tap and attached the missing
  SBOMs, and the run still went red, so anyone reading the status alone would
  have hunted for a problem that had just been fixed.

  A version already on the registry is now skipped with a notice. The skip is
  deliberately narrow — it fires only when the registry holds that exact
  `name@version`, and every other publish failure (auth, OIDC, network) still
  fails the step. `npm view` erroring is treated as "not published", so a
  network blip makes warden ATTEMPT the publish rather than assume it happened:
  wrong in the safe direction. A re-drive that publishes nothing says so
  explicitly rather than leaving it to be inferred from a green tick.

- **A release no longer loses its SBOMs to an unrelated credential.** goreleaser
  publishes the GitHub Release and THEN pushes the Homebrew cask, so a bad tap
  credential fails a step that runs AFTER the release already exists — and every
  later step in that job was skipped by default. v0.31.0 shipped its binaries,
  checksums and cosign bundle with **no SBOMs at all**, because that push was
  rejected. For a tool whose subject is supply-chain provenance, losing the
  supply-chain artifacts to a packaging credential is the wrong thing to lose.

  The SBOM step now runs on `always() && !cancelled()` and decides from the
  RELEASE rather than from an exit code — attaching artifacts if and only if a
  release exists to attach them to, and warning rather than failing twice when
  goreleaser died before publishing. That is the rule the `major-tag` job in
  the same file already adopted after v0.19.0, where a bad tap credential
  stranded the floating `v0` tag; the lesson had simply never reached the step
  beside it.

  A test now enforces both halves for every step that uploads a release asset,
  so it reaches the next one automatically: the step must survive an earlier
  failure, and any step that swallows a tool's exit code with `|| true` must
  verify the tool produced something. `nox scan` exits non-zero on findings
  even when baselined, so its artifacts — not its status — are what stand
  between a green release and an empty SBOM.

  Also scoped `GOTOOLCHAIN: auto` to that step: nox's Go floor can move past
  warden's, and `setup-go` pins `GOTOOLCHAIN=local`, which turns that into a
  hard failure. The same shape already documented in `provenance-main.yml`.

## [0.31.0] - 2026-08-26

Two things warden could not previously say: what the forge REQUIRED, and what
the machine was doing. Both are the same omission — a verdict reported without
the context needed to judge it.

### Added

- **A step that failed on a starved machine says so, without pretending to know
  it.** A command that fails because the box was oversubscribed is
  indistinguishable from one that fails because the code is broken: both are a
  non-zero exit, and "step test failed" is a claim about the change. On a box
  carrying 10.9x its cores that claim was false — a suite that fits a 10-minute
  budget when idle hit it under contention, and the author was told their commit
  had been rejected (#249).

  A failing step now reports the machine's state beside the verdict when the
  load average is at least 4x the core count:

      This ran at 109.00 on 10 core(s) — roughly 10.9x oversubscribed. A
      wall-clock failure here may be the machine rather than your change;
      warden cannot tell which, so the verdict above stands.

  It lands in the finding's `Why` — warden's own explanation — and never in
  `Message`, which carries the tool's output verbatim.

  **Deliberately not a reclassification.** Mapping a timeout to `EX_TEMPFAIL`
  was the obvious request and is refused: an infinite loop times out too, and
  *sooner* when starved, so warden would be telling an author their genuine
  deadlock was a busy machine — the same over-claim reported here, facing the
  other way. The status, the verdict and the exit code are untouched. Only the
  evidence a human needs to judge it is added, which warden was not collecting
  at all: nothing in the codebase read load, and no record carried machine
  context.

  A platform with no load average — Windows has none — reports UNKNOWN and
  prints nothing, rather than a zero that would read as an idle machine.

  Note this reaches the developer at the moment of failure and not through the
  attestation, because a rejected commit has no attestation: the run returns
  before a note is written.


- **`warden evidence --approvals` reports the branch RULE, not just the
  outcomes.** Two repositories produced an identical line — twelve changes,
  twelve independent approvals — where one required review and enforced it and
  the other merely happened not to skip it. The first has a control; the second
  has a habit, and an auditor could not tell them apart. warden's own CC8.1
  limits text already conceded the gap: "a change merged with administrator
  privileges past a required review appears as unapproved" is warden admitting
  it could see the outcome and not the rule.

  The report now states, before the counts, what the forge requires: approving
  reviews, stale-review dismissal, last-push approval, conversation resolution
  — and whether any of it binds administrators. That last one decides whether
  the rest is a requirement or a default, so it is never omitted:

      Branch rule (`main`). pull request required, but no approving review is;
      stale approvals dismissed on new commits; all review threads must be
      resolved. NOT enforced against administrators, so each rule above is a
      default an admin may merge past.

  The CC8.1 control text changes with the rule rather than describing approvals
  generically, so "0 independent approvals" reads as the configuration choice it
  is instead of sixteen control failures.

  **Three states, kept apart.** Reading branch protection needs admin rights, so
  an ordinary token gets 403 — and that is NOT the same as a branch having no
  rule. A 404 is the forge answering that there is none, which is a finding; a
  403 is warden failing to look, which is not. Folding them together would put
  a control-gap accusation in an evidence document on the strength of a
  permission warden does not hold.

  **Its own limit, stated in the report.** Forges expose no history of their
  protection settings, so this is the rule in force WHEN THE REPORT WAS
  PRODUCED, not the rule that applied to each historical change. A rule enabled
  last week reads as though it always applied, and the document says so.

## [0.30.2] - 2026-08-24

Ships what 0.30.1 could not: the npm channel, and binaries built against a
patched standard library.

### Security

- **Built with a patched Go toolchain.** warden pinned `toolchain go1.26.4`, and
  govulncheck reported REACHABLE call paths from warden's own code into that
  toolchain's standard library — `GO-2026-6218` (net/url), `GO-2026-6090`
  (crypto/tls) and `GO-2026-5972` (encoding/asn1). Now `go1.26.7`; verified
  before and after under the resolution CI performs, 4 reachable
  vulnerabilities and exit 3 becoming none and exit 0.

  The `go` directive is untouched, so nothing importing warden has its floor
  raised. A stale toolchain line is worse than a missing one: the file looks
  like somebody already considered it, and nothing re-checks when a patch lands.
  (#242)

### Fixed

- **The npm channel could miss a release the other channels shipped.** 0.30.1
  published binaries, checksums, SBOMs and the Homebrew tap, and did not publish
  to npm — `npx @klarlabs-studio/warden` stayed on 0.30.0 while every other
  channel moved. The release run reported failure; the release itself existed,
  so nothing downstream noticed.

  The npm job built its binaries with `go run
  github.com/goreleaser/goreleaser/v2@latest`, which is two faults in one line.
  Unpinned, so the release toolchain can change under a tag that was already
  tested; and built FROM SOURCE, which binds the release to goreleaser's own Go
  floor. That floor moved to 1.27, warden targets 1.26, `setup-go` pins
  `GOTOOLCHAIN=local`, and the job died before it built anything:

      goreleaser/v2@v2.18.0 requires go >= 1.27.0 (running go 1.26.6)

  It now uses the same pinned `goreleaser-action` the sibling job has always
  used — the action ships a goreleaser binary, so publishing no longer depends
  on the runner's Go being new enough to compile one. `provenance-main.yml`
  already carried the same fix for the same failure with nox; the release
  workflow never got it.

## [0.30.1] - 2026-08-24

One diagnosis, reported about warden's own trunk, that named a cause which had
not occurred — and a report that now says which of its exceptions can never be
closed.

### Fixed

- **A note that names no commit is no longer reported as one naming a different
  one.** `warden doctor` said `UNBOUND (note describes another commit — history
  was rewritten)` about seven commits on this repository's own trunk. Their
  notes describe no commit at all: `commit_sha` is empty, and every one was
  written by warden 0.8.3–0.9.0 between 4 and 6 July 2026 — before records were
  bound to commits at all (0.10.0). Nothing had been rebased.

  `BindsTo` is false in two different worlds and `AttestDefect` returned the
  same defect for both, so the label asserted a cause that never occurred and
  pointed the reader at `reattest`, which can do nothing for a note with no
  binding to repair. The new `DefectUnbindable` says what is true and that it is
  permanent.

  Fourth instance of this shape, and the verdict is unchanged: both still fail,
  and `verify` still refuses them. Naming a cause is not softening it.

- **`warden evidence` says which exceptions can never be closed.** An exception
  list reads as a backlog. Where some of it is not — a pre-binding note cannot
  be repaired by any action — the report now says so, and says how many.

  Deliberately NOT reclassified as "outside the control", which was the obvious
  alternative: the control WAS operating, a gate ran and recorded it, and moving
  those commits would shrink the exception count by editing the definition
  rather than by fixing anything. An exception count that falls because the bar
  moved is exactly what an auditor is entitled to be suspicious of. The
  reasoning is recorded on `PreBindingExceptions` so the decision is not
  rediscovered as an oversight.

## [0.30.0] - 2026-08-23

A gate that could not tell a bypass from a commit no human ever touched, and
four claims it made that its evidence did not support.

Every fix here is one defect wearing different clothes: warden asserting more
than it observed. The worst of them had reached a signed compliance artifact,
where an expired token turned ten reviewed changes into ten reported review
bypasses — at exit 0, with a stable digest and a control mapping attached.

### Added

- **`forge.accept_authored`: a gate that can tell "a human bypassed me" from
  "no human was ever here".** warden's gate is a client-side pre-push hook, so
  a commit the FORGE creates — a squash merge, a web edit, a Dependabot or nox
  remediation commit — was never on a machine where warden could run. Under a
  required gate those commits can never pass, so a repository either stops
  merging bot pull requests or reaches for the admin override; this repository
  had two dependency PRs blocked for days, and `docs/ci-provenance-gate.md`
  had predicted exactly that.

  Two halves, and the first ships regardless of configuration. A forge-authored
  commit is now REPORTED as one instead of as `no warden note (pushed with
  --no-verify, or made outside warden)` — two developer-bypass causes, both
  wrong, aimed at whoever opened the pull request. Naming the cause is not
  permission: the default still fails.

  The second half, opt-in, lets such a commit pass. What makes that safe is the
  signal it keys on. The committer field says `GitHub <noreply@github.com>` and
  is free text any attacker sets with one flag; a gate reading it would enforce
  nothing. GitHub *signs* the commits it creates, so warden instead requires a
  signature **git could verify** against a pinned FULL fingerprint. Measured:
  for a commit whose key is absent from the keyring git reports `%G?=E` and an
  empty `%GF`, while `%GK` — the 64-bit key id — stays populated, because it
  travels inside the signature packet. So the key id is exactly as trustworthy
  as the thing being checked, and is never matched on.

  Default off, and read from the range's BASE ref like the trusted-signer
  roster, for the same reason: a pull request that could enable this in its own
  head would be deciding whether it has to be gated at all. Accepted commits
  are counted and reported separately — *"N accepted as forge-authored — the
  forge signed them; warden ran NO checks on them"* — because a weaker claim
  that reads as a stronger one is the failure this project exists to prevent.

  GitHub-specific by design. A self-hosted GitLab or Gitea may not sign what it
  creates, and there is nothing safe to key on when it does not.

### Fixed

- **`warden verify` named two causes that were both the opposite of the truth.**
  A commit with NO note reported `note is unsigned but a trusted key was
  required`, and a commit WITH a note that does not attest it reported `no
  intact warden note`. Each message described the other one's situation.

  `res.Signed` is false in two different worlds — a note carrying no signature,
  and no note at all — so with a roster configured the absent case was caught by
  `pinned && !res.Signed` and the honest branch below it became unreachable.
  Anything that fell past the signature checks then got "no intact warden note",
  including notes sitting right there that simply bind elsewhere.

  Both now read from `Record`, which is nil only when the note is absent —
  `VerifyWithPolicy` returns an ERROR when a note cannot be READ, so absent and
  unreadable stay distinct. An unbound note is now named as one, and points at
  `warden why`, which prints it. `warden doctor` already classified this case
  correctly as UNBOUND; the two surfaces no longer disagree about one fact.

  Third instance of this shape in this file's history — 0.24.1 fixed a note-read
  error collapsing into the absent case. The tests are why it survived: three of
  the six `printVerify` fixtures described notes that exist (signed, invalid
  signature, unsigned) while constructing no `Record` at all, so they asserted
  note-property messages about the absent-note state and agreed with the code.
  Fixtures corrected and both directions covered.


- **`warden evidence --approvals` no longer reports a forge it could not read
  as a forge with no pull requests.** A non-zero `gh` exit was folded into "no
  pull request", conflating *the forge has no PR for this commit* with *warden
  could not look*, and `Available()` only checked that `gh` was on `PATH`. With
  a valid `gh` but no working credential, the same ten commits that report
  "merged through a pull request nobody approved" instead reported "not
  associated with a pull request" — exit 0, nothing on stderr, and a signed
  evidence document asserting that ten changes bypassed review entirely. Every
  one of them had gone through a pull request.

  Three changes. A preflight (`Reachable`) proves the repository is actually
  readable before anything is written; when it fails the run exits 2 naming
  gh's own cause and produces no document, because an evidence artifact that is
  silently wrong is worse than none. Per-commit outcomes are now read from the
  HTTP status rather than the exit code, so a genuine 404 stays the real
  finding it is. And what the preflight cannot cover — a rate limit partway
  through a long run — becomes an explicit **undetermined** state that outranks
  the other four, gets its own row, and is excluded from the approval
  population, so the report says "these counts describe 7 changes, not 10"
  rather than quietly answering for three it never read.

  This is the defect this project is named for: warden asserting more than its
  evidence supports. It is worth recording that it reached a compliance
  surface.

- **The evidence document identifies the repository, not the machine that
  produced it.** The header, the JSON `repository` field and the OSCAL title
  all carried `os.Getwd()` — an absolute local path, which two clones of one
  repository disagree about, an auditor cannot resolve, and which puts the
  producer's home directory in a document that leaves the organization. It now
  uses the `origin` remote, the same identity `warden attest` already used, and
  a repository with no remote says so instead of naming a path. The evidence
  digest never covered this field and still does not, so it stays reproducible
  across clones.

- **A hook preflight that timed out no longer reports the binary as corrupt.**
  The shim time-boxes a `warden --version` call so a binary that cannot start
  fails fast instead of wedging every commit. But it treated *any* non-zero
  result as proof the binary was broken, and told the developer to strip a
  Gatekeeper quarantine or reinstall — so a machine merely busy enough to blow
  the 15s budget sent someone to fix something that was never wrong. It now
  distinguishes the timeout convention (124) from a genuine failure to run and
  names what actually happened. Both still fail closed; they no longer share a
  cause.

  Found because it was also failing warden's own test suite (#228): the two
  shim tests execute the shim end to end, so under a full gate run — race
  suite, lint and scanner competing for one machine — they were asserting on
  wall clock they did not control, taking 60s where they take 0.3s alone. The
  15s budget is a real product decision for a git hook and was not widened to
  suit them; the tests now bypass the timeout wrapper instead.

- **A signed VSA no longer carries the remote's credential.** `normalizeRemote`
  passed any URL-form remote through untouched, so a CI checkout's
  `https://x-access-token:<token>@…` origin — or the equally valid bare
  `https://<token>@…` form — reached `resourceUri` and the policy URI verbatim,
  and `--sign` then signed it into an envelope built to be handed to somebody
  else. All userinfo is now stripped: the credential is as often the username
  as the password, and these URIs identify a repository rather than being clone
  commands, so they lose nothing by it. `warden evidence` makes the same call;
  the two artifacts must not disagree about what is safe to publish.

## [0.29.2] - 2026-08-22

Evidence someone other than its author can use: the approval half of change
management, and an audit that no longer depends on the machine that ran
`warden init`.

### Added

- **`warden evidence --approvals`: the other half of CC8.1.** warden observes
  the gate, not the review, so change-management evidence stopped at "these
  checks ran". This reads the forge's record — the pull request each change
  arrived through, its author, and who approved it — and reports four states
  kept deliberately apart: approved by someone else, self-approved only, nobody
  approved, and no pull request at all.

  A self-approval is a record of a review that did not happen, and is counted as
  such. A bot approval never counts on its own. Expect an uncomfortable number
  the first time you run it: a single-maintainer repository shows zero
  independent approvals, because that is true, and the report says so instead of
  leaving an auditor to find out.

  Opt-in — one forge call per commit.

### Fixed

- **An audit no longer needs the machine that ran `warden init`.** The adoption
  point is written to `.git/warden/adoption` — local, untracked, per-clone
  state — so a fresh clone got "warden was never initialized in this repo" and
  no report at all. Tolerable for `warden doctor`; fatal for `warden evidence`,
  where an artifact only one laptop can produce is not evidence, because the
  person checking it cannot reproduce it. Six of eight repositories in one
  fleet were in exactly that state.

  When the file is absent, the adoption point is now derived from
  `refs/notes/warden`, which is shared: the parent of the earliest noted commit
  on the branch — the point at which the gate demonstrably began operating.
  Same population, same digest, on any clone. A repository with no notes at all
  says nothing has been gated rather than inventing a start date.

## [0.29.1] - 2026-08-22

Rolling 0.29.0 across a fleet found the ordering bug below within the hour,
and the evidence command is the other half of the same question: a gate is
only useful if someone else can read what it did.

### Added

- **`warden evidence`: the audit, shaped for the person who signs the opinion.**
  `warden audit` answers "is this branch's provenance intact". An auditor asks
  a different question — over this period, what changed, which changes went
  through the control, and what are the exceptions — and answering it from
  `audit` output meant a spreadsheet and a covering note every quarter.

  Same records, three readers: `--format md` for the auditor, `json`
  (versioned `warden.evidence/v1`) for a GRC platform to ingest on a schedule,
  and `oscal` for tooling that speaks NIST assessment-results. Scope it with
  `--from` / `--to`, and select control catalogues with `--frameworks`.

  What makes it evidence rather than a report: a complete **population** rather
  than a sample, reconcilable against `git log`; exceptions carrying the
  *specific* reason warden could not vouch for each commit, distinguishing a
  bypass from a never-pushed branch from a squash-merge binding gap; a stable
  digest so a re-run can be told from an edit; and the verification command, so
  the verdicts can be re-derived without trusting the document.

  Every mapped control states what it does **not** evidence, next to what it
  does — approval, check adequacy, deployment, key custody. Evidence is
  rejected for claiming too much far more often than for proving too little.
  See [docs/grc-evidence.md](docs/grc-evidence.md).

### Fixed

- **An unstamped binary reports the version it was built from.** `Version` fell
  back to a literal in the source, so anything installed with `go install`
  reported that number indefinitely. A nuisance in `warden --version`, and a
  defect in `warden evidence`, where the producing tool's version is part of an
  artifact somebody signs. It now reads the module version — or `dev+<commit>`
  — from the embedded build info when ldflags did not set one.

## [0.29.0] - 2026-08-22

A gate that cannot report is a gate nobody can rely on. This release is about
the case where the forge itself is the thing that stopped working.

### Added

- **`status.enabled`: publish the gate verdict where CI cannot run.** A private
  repository past its Actions spending limit does not fail its jobs — it never
  starts them. Every required check reports `failure` with zero steps executed,
  and every pull request is blocked indefinitely. The gate still ran locally and
  still wrote a signed note; it had no way to tell the forge.

  With `status: {enabled: true}`, a passing, pushed run posts a commit status
  through the `gh` CLI already used for pull requests — no Actions minutes, no
  runner, no token held by warden. The context is `warden/gate` — a name warden
  alone writes. Publishing under the Action's own job name was the first
  attempt and does not work: GitHub keeps a status and a check run as separate
  entries under a shared name and requires both to pass, so the green status
  just sat beside the Action's red check run. Requiring `warden/gate` is
  therefore an explicit protection change, which is the honest shape — a repo
  is choosing to accept a locally-produced verdict.

  Off by default: publishing writes to a surface other people read as CI, and
  nobody should acquire that behaviour by upgrading. A failing gate publishes
  nothing. A forge that refuses the status produces a warning, never a rollback
  — the push has already happened by then. See
  [docs/status-without-ci.md](docs/status-without-ci.md).

- **`warden attest --sign`: the claim survives being carried.** `warden attest`
  emitted a bare statement, and in practice whatever carried that statement
  onward did the signing — so a build platform attaching warden's verdict to a
  container image produced an envelope signed by the build platform, leaving a
  consumer able to conclude only "the builder says warden said this". Which is
  not what warden said.

  `--sign` emits a DSSE envelope signed with the same key that signs notes, so
  one trust decision — the `trusted_keys` roster in `.warden.yaml` — governs
  both. The envelope names the signing fingerprint as its `keyid`, so a verifier
  holding a roster selects the right key rather than trying each in turn, and
  DSSE's PAE binds the payload type and each field's length into what is signed
  rather than the payload alone — without it, identical bytes could be
  re-presented under a different media type and still verify. Signing with no
  key available is an error rather than an unsigned envelope: a caller who asked
  for a signature and silently got none would ship something nobody can verify.

  (#215. Shipped in 0.29.0; these notes omitted it until 2026-08-23.)

### Changed

- **Releases sign `checksums.txt` into one `.bundle` instead of a `.sig` plus a
  `.pem`.** cosign 3 deprecated `--output-signature`/`--output-certificate` and
  refuses them outright without `--new-bundle-format`; releases only kept
  working because the installer action was pinned to a version that still ships
  cosign 2. The signing format was therefore one dependency bump away from
  failing a release, at the step that runs after the GitHub Release already
  exists. The bundle also carries the Rekor inclusion proof, so a verifier
  fetches one asset rather than two and can check transparency-log membership
  offline.

  Verifying a release from this version on:

  ```bash
  cosign verify-blob --bundle checksums.txt.bundle \
    --certificate-identity \
      "https://github.com/klarlabs-studio/warden/.github/workflows/release.yml@refs/tags/vX.Y.Z" \
    --certificate-oidc-issuer "https://token.actions.githubusercontent.com" \
    checksums.txt
  ```

  v0.28.0 and earlier are unaffected and still verify with `--signature` and
  `--certificate`.

- **cosign and GoReleaser versions are named, not inherited.** The cosign
  installer's default moved from v2 to v3 between its own releases, so which
  cosign signed a release was a fact you had to infer from an action SHA. It is
  now `cosign-release: v3.0.6` in the workflow, and GoReleaser is pinned to an
  exact version rather than `~> v2`.

- **The shared CI bar is pinned to a commit.** It was `@main`, which meant
  anyone able to push to another repository could change this one's gate.
  Dependabot now bumps the actions weekly, so pinning produces reviewable diffs
  rather than rot.

## [0.28.0] - 2026-08-17

A gate should not spend its output on notices nobody can act on, and should not
leave litter in the repositories it runs in. Both of the below were found by
using warden rather than by reading it.

### Added

- **An upgrade re-pins the hook shims itself.** Installing a new warden left
  every armed shim recording the previous version, and the shim reported it on
  every single run until someone ran `warden hooks repin` by hand:

  ```
  warden: hook pins 0.26.0, PATH has 0.27.0 - running 0.27.0
  ```

  The notice described a difference that changed nothing — a warden on PATH runs
  whatever the pin records, so the number was merely stale. A permanent warning
  with no action behind it is how a gate teaches people to read its output past
  rather than at, which is the opposite of what a gate is for.

  A run now re-pins its own shims, before gating, so a run that exits early
  still does it.

  **Only forward.** `warden hooks repin` still moves the pin in either direction,
  because a person asked for it. This decides on its own, and pinning BACKWARD
  would be a real change rather than bookkeeping: a checkout with no warden on
  PATH downloads exactly the pinned version, so a silent backward pin would turn
  one developer running an old binary into a repository that fetches an old
  binary for everyone.

### Fixed

- **Re-pinning could move the pin and say nothing.** It went through `SetHook`,
  which also maintains the hooks selection in `.warden.yaml` — installing the
  shim first and writing the config second. On a repository whose config could
  not be parsed, the pin had already been rewritten when the config write
  failed; `SetHook` returned an error, the caller skipped its `repinned X -> Y`
  line, and the pin moved silently.

  `RepinHook` rewrites the shim and nothing else, which is all a re-pin ever
  meant. It also stops re-pinning from touching a user's config at all, and
  makes `warden hooks repin` work on a repository whose config is broken —
  which is a moment when you would rather the gate still functioned.

- **A killed run left its worktree registration behind forever.** Teardown is a
  deferred `Remove`, and a deferred `Remove` does not run when the process is
  killed — a CI timeout, a cancelled hook, a Ctrl-C. The directory leaks too,
  but it lives under the OS temp dir and is reaped eventually; the registration
  under `.git/worktrees` has no such janitor.

  Found in a repository carrying nineteen of them, every one reported by
  `git worktree list` as prunable, together pinning nineteen detached HEADs so
  `git gc` could not release the objects they reached. Nothing was visibly
  broken, which is why they had accumulated.

  Creating a worktree now sweeps the dead ones first, so recovery is automatic
  rather than a command someone has to know about. Deliberately not
  `git worktree prune`: that drops every entry whose directory is missing,
  including worktrees warden did not create — someone else's, on an unmounted
  volume, absent rather than dead. Warden runs inside other people's
  repositories and collects only its own litter. A worktree still on disk is
  left alone whatever its name, so a concurrent run is never disturbed.

## [0.27.0] - 2026-08-13

Provenance now survives `gh pr merge --squash --delete-branch`, which is the
default merge path on most repositories and previously destroyed it silently. A
field report (#212) from a repo that had gated every commit for months and still
showed 100% UNVERIFIED on its trunk drove all of the below.

### Added

- **Attested commits are anchored, so gc cannot collect the evidence.** A git
  note SURVIVES garbage collection; the commit it annotates does not. Deleting
  the merged branch — the default, and what removing a worktree does too — makes
  the attested commit unreachable, the next gc prunes the object, and the note is
  left dangling over nothing.

  Re-attestation then failed in the least helpful way available: `NotedCommits`
  still listed the sha, `TreeSHA` errored, and the candidate was skipped
  silently, so the squash commit reported "no warden note" and read as though it
  had never been gated. The field report blamed notes staying local; the gate
  already pushes them, so that was never the mechanism.

  Attested commits now get a ref under `refs/warden/attested/`, written at gate
  time and at re-attestation and pushed alongside the notes. `reattest --all`
  backfills anchors for notes written before this existed — worth running once on
  an older repository, before its next gc. Commits already collected are skipped;
  there is nothing left to save.

- **Re-attestation carries the original attestation, so CI needs no signing
  key.** `reattest` re-signed with the LOCAL key. That is invisible on a
  developer machine, where the local key is usually the key that signed the
  original, and fatal on a runner, where it is ephemeral: notes came out "signed
  by untrusted key" and the repository's own roster correctly rejected them. A
  merge-time repair job would have needed a provenance-signing key as a CI
  secret.

  Copying the source signature is not available — it covers a payload containing
  `CommitSHA`, so a copied note would verify while attesting the WRONG commit,
  and commit binding is exactly what stops a signed note being transplanted.

  Instead a re-attestation carries the original record whole in
  `carried_original`, and a verifier judges it on facts it can check itself: the
  carried record is validly signed by a roster key and attests the source, and
  the two commits have IDENTICAL TREES, read from git objects rather than claimed
  by the note. The re-attester contributes only a pointer, and a wrong pointer
  fails the tree comparison — so it needs no trust and no key.

  `carried_original` is deliberately OUTSIDE the signing payload. Any new field
  changes the bytes every version signs over, so a warden that predates it drops
  the field, re-marshals, and reports "signature does not verify" — which reads
  as tampering rather than version skew. Excluded, an older verifier sees the
  payload it always saw.

- **`warden-reattest` action** for `pull_request: [closed]` — the only moment the
  squash commit exists and the branch has not been deleted, which is what makes
  the repair automatic instead of something to remember. Needs no signing key,
  per the above. Warns when the repository pins no `trusted_keys`, since a runner
  recognizes a validated source only by its signer.

- **`warden-doctor` action** audits the branch itself. `warden-verify` checks one
  commit — normally the PR head, which still carries its note and passes — so it
  could stay green permanently while trunk provenance was zero. `warden-verify`
  now also states on every PR what it does not cover.

- **`warden doctor --ci`** exits 3 on drift. Drift and a doctor that could not run
  were both exit 1, so an unadopted repository or a shallow clone would have been
  reported as tidy, actionable drift — the same "looks like coverage" failure the
  new action exists to fix. The flag carries the new code so gating on
  `warden doctor` exiting 1 keeps working.

- **`warden reattest --all --dry-run`.** Omitting `--push` was not a dry run and
  was widely read as one: it still wrote local notes, and the field report watched
  its note count climb from 222 to 301 during what it took to be a preview. The
  plan is produced by the sweep's own rules, so it is the run's decision made
  twice minus the writing. The sweep also prints a line per commit — ~94 commits
  produced no output for over ten minutes, which is indistinguishable from a hang.

- **`warden hooks repin`.** `warden status` reported pin drift and named
  `warden hooks enable <hook>` as the fix. That works and reads wrong: "enable"
  describes arming, so the remedy for a stale pin looked like it would change
  whether the hook runs. `repin` rewrites armed hooks and skips disabled ones.

- **`warden status` reports which provenance mode the repository is in.** With no
  `trusted_keys` a note proves "a warden ran here", not "a warden I trust ran
  here" — a distinction that took reading the verify action's YAML to discover,
  while hooks reported armed and the repository looked healthy. The line also says
  whether this machine's key is on the roster: a repository can enforce a roster
  this machine is not on, in which case the gate still runs but verify will reject
  its notes.

### Fixed

- **An untrusted note no longer squats a commit.** Re-attestation stopped at
  `Attests()` — evidence, chain, and commit binding — which says nothing about WHO
  signed, so anything able to write a note could permanently block a trusted one.
  The only repair was removing the note and force-pushing the shared notes ref,
  which a protected repository may refuse.

  The asymmetry was the tell: `treeEqualSource` already refused to copy FROM an
  untrusted note while this path refused to REPLACE one, so warden was stricter
  about what it carried than about what it defended. Whether the repository
  enforces at all is decided by the configured roster, so a repository that pins
  no `trusted_keys` is unaffected.

## [0.26.0] - 2026-08-10

### Added

- **Dependency drift is recorded in the provenance note.** `RunRecord` gains
  `dependencies_drifted`, populated on a pre-push run when the installed
  packages did not match the commit's lockfile.

  `dependencies` digests the lockfiles the **commit** carries. Because warden
  exposes `node_modules` from the live checkout rather than reinstalling, those
  digests were never a claim that the run resolved against them — a caveat that
  lived only in a source comment, where no verifier could read it. A signed
  note showing digested lockfiles and nothing else overclaims by omission.

  A terminal warning would not have fixed that: terminal output is ephemeral,
  and the note is the durable artifact warden exists to produce. The field sits
  inside the evidence chain and the signature, so the attestation says what it
  actually knows (#204).

  Detection is best-effort and the record does not pretend otherwise: an absent
  field means nothing was detected, not that the install was verified. yarn and
  pnpm write no equivalent manifest, and a never-installed tree reports
  nothing.

## [0.25.0] - 2026-08-10

### Added

- **Dependency-drift detection.** Warden exposes `node_modules` from the live
  checkout rather than reinstalling — a per-run `npm ci` is the dominant cost
  on a large JS repo — so the tracked tree comes from the commit and the
  dependency tree comes from the machine. After a branch switch without a
  reinstall, a local `npm link`, or a half-applied upgrade, the checks run
  against dependencies the commit does not specify, and CI can legitimately
  disagree. The README said "warden cannot currently detect this"; it can now.

  `git.DetectDepDrift` compares each committed lockfile against npm's
  `node_modules/.package-lock.json`, the manifest of what is actually
  installed — two file reads and a map diff per lockfile, no install and no
  network.

  Best-effort by construction: no lockfile, no install, or a package manager
  that writes no hidden lockfile reports nothing rather than a false alarm.
  Silence means "nothing detected", not "verified clean". Not yet surfaced in
  run output — where the warning belongs is a product decision tracked in
  #204 (#210).

## [0.24.4] - 2026-08-08

### Changed

- **`go.klarlabs.de/statekit` v1.12.0 → v1.13.2.** v1.13.0 regressed
  `viz.ParseNativeJSON` — statekit's own XState exporter collapses a group of
  one eventless transition to a JSON object, and the parser accepted only an
  array, so statekit emitted output statekit could not read. v1.13.1 fixed
  that; v1.13.2 additionally removed a 12 MB darwin/arm64 executable that had
  been committed at statekit's module root since June and shipped in every
  release through v1.13.1, taking the module zip from 12.6 MB to 6.2 MB.
  warden does not import `statekit/viz`, so the regression was never
  reachable here — the download size is the reason this lands on v1.13.2
  (#209).
- **`golang.org/x/crypto` promoted to a direct requirement.** warden imports
  it directly, so `go mod tidy` on main was not a no-op; `golang.org/x/term`
  is a transitive of it that `go.sum` was missing (#202).

## [0.24.3] - 2026-08-08

### Changed

- **`cli` coverage: 81.3% → 83.0%.** `.coverctl.yaml` exempts `internal/cli`
  from the per-file floor for a sound reason — a command entry point blocks on
  stdio or a server loop, so a per-file rule there would measure how testable a
  `main()` is — with the consequence that `cli` is enforced at the domain level
  only, and it was the domain closest to its 80% floor while being where every
  new command lands. `why`, `attach` and `reattest --all` are now covered
  through their real output rather than left to the domain average: the trace
  notarization line's three states, the base-policy and unsigned wordings, the
  no-live-run answer, the sweep that actually writes, and reattest's usage
  errors. The exemption is unchanged (#194).

### Fixed

- **The gate no longer aborts with `.git/index: Not a directory` when it runs
  from a git hook.** Git exports `GIT_INDEX_FILE`/`GIT_DIR` to hook processes,
  usually as paths relative to the live checkout. The `rebase` step's git
  subprocesses (and the coding-agent step's shell) did not scrub them, so with
  their working directory inside the disposable worktree — where `.git` is a
  gitfile, not a directory — `.git/index` resolved *through* that file and git
  died with ENOTDIR. Every `git commit` and `git push` in an affected repo was
  blocked before `vet`/`test` ever ran, and because `warden run pre-commit`
  carries no such variables the failure was invisible to manual testing.
  Warden's own git wrapper and the shell steps already scrubbed these
  (`git.ScrubHookEnv`); the fix routes the two remaining subprocess sites
  through the same baseline (#205).

### Documentation

- **The "runs clean" claim now carries its dependency caveat.** The README's
  first Makefile-comparison bullet said every check runs in a worktree "seeded
  from the commit, so passing in warden means passing in CI — reproducibly".
  The *tracked* tree is seeded from the commit; gitignored dependency
  directories are exposed from the live checkout instead, deliberately, because
  a per-run reinstall is the dominant cost on a large JS repo. A `node_modules`
  that has drifted from the committed lockfile is therefore what the checks see,
  and CI installing fresh can legitimately disagree — the exact failure the
  sentence promised to eliminate.
  The bullet is now narrowed to the tracked tree, a new
  *Dependencies come from your checkout* section states the trade and how to
  rule it out, and `RunRecord.Dependencies` says in the type what it does and
  does not attest. Also noted there: hardlink exposure shares inodes, so a tool
  that rewrites a dependency file in place writes through to the live checkout
  (#204).

## [0.24.2] — 2026-08-03

### Fixed

- **`warden doctor` no longer exits 1 on a correctly gated history.** `Counts`
  re-derived its classification from `HasNote` rather than from the commit-state
  partition, so every note-less commit landed in `unverified` — including the
  states the partition exists to keep out of it. A span-covered commit (every
  commit below the tip of a gated multi-commit push) printed
  `✓ (covered by the gated push …)` and was counted unverified one function
  later, so an ordinary three-commit PR printed all ✓ and exited 1. A branch
  with no remote-tracking ref printed `These are not bypasses` directly above
  the exit code that failed on it.

  `Counts` now returns a `Tally` whose buckets switch on the same predicates as
  the partition: `Verified`, `Covered`, `Unverified` and `Unknown` account for
  every commit exactly once, with `Defective` a subset of `Unverified`. The two
  new buckets are surfaced in the summary line, the audit JSON (`covered`,
  `unknown`), the axi output and the MCP audit shape. `Unverified` still covers
  a defective note, a squash-merge binding gap and a real bypass, so the gate is
  aimed rather than loosened.

- **A gated push that could not write its note now says so.** The write error
  was only consulted under `--attest-only`; in the gate path it was swallowed
  entirely. Worse, because signing runs first, such a run reported
  `provenance note written UNSIGNED: …` — asserting a note had been written when
  none was. `git notes add` fails without a committer identity, which is the
  same root cause fixed for `--attest-only` in #183. The write stays best-effort
  (the push has already happened) but is no longer silent, and the unsigned
  warning is suppressed when nothing was written.

## [0.24.1] — 2026-08-02

### Fixed

- **A corrupt provenance note is no longer reported as a missing one.**
  `verdictFor` collapsed a read error into the absent case, so a note that
  existed but would not decode was reported as `no warden note (pushed with
  --no-verify, or made outside warden)`. Both causes named there are wrong for a
  malformed note, and the message sent the reader to hook configuration while
  the actual remedy is to restore the blob — re-committing through the gate does
  not touch it. `ReadNote` already distinguished the two; the distinction was
  discarded one line later.

  Adds the `unreadable` verify reason, whose hint names the real cause and the
  real fix. Encountered in practice after `git notes merge -s cat_sort_uniq`
  concatenated two records for one commit, doubling the blob and breaking JSON
  parsing. (#195, #196)

### Changed

- Two doc comments in `internal/domain/externalrun.go` pointed at
  `service.VerifyPolicy`, which does not exist. The type is
  `service.ExternalPolicy`. That file defines the weaker-claim boundary and its
  comments are where a reader learns that `verify` refuses external attestations
  by default, so the pointer being wrong mattered more than its size. (#193)

## [0.24.0] — 2026-08-02

### Added

- **`warden attest-external` records an existing CI run as the attestation.**
  A post-merge job can now attest the merged commit by naming the run that
  already did the work, instead of re-running the same checks a second time on
  the same tree:

  ```sh
  warden attest-external --checks lint,test --push
  ```

  It is a separate command rather than a flag on `run`. ADR 0003 sketched
  `run --attest-external`, but `run` means "run the hook pipeline", and a flag
  on it meaning "run nothing" would put the strong claim and the weak one on a
  single code path. Keeping the two impossible to confuse is the design.

  Detection copies only what the platform states about itself — run id, attempt,
  repository, url. `--checks` is **required and never inferred**: every other
  field is a fact warden observed, while what passed is a claim about work
  warden did not do, and warden does not manufacture that claim on the
  operator's behalf. (#189, ADR 0003 Phase 1; read side landed in #185)

### Changed

- **`AGENTS.md` is tracked instead of excluded per-clone.** It sat in
  `.git/info/exclude` — a local rule — so it had never been committed and
  existed on exactly one machine. Its contents are project knowledge rather
  than personal preference: the provenance invariants, the failure modes that
  cost hours to rediscover, the exit-code table, the notes-race recovery. A
  fresh clone got none of it. Rewritten in the same pass, having drifted far
  enough to mislead — it claimed v0.12.0 against a shipped v0.23.2, and pointed
  at `/brief` and `/capture` skills removed on 2026-07-21. (#190)

## [0.23.2] — 2026-08-02

### Fixed

- **A losing notes push is reconciled instead of dropped.** Since 0.22.0 two
  things write `refs/notes/warden`: a developer's machine on every gated push,
  and CI on every merge to `main`. `PushNotes` is a plain non-forced push, so the
  second writer was rejected non-fast-forward — and the caller discarded the
  error.

  The note then existed on exactly one machine. The commit verified there and
  read as an **ungated bypass everywhere else**, including in the CI gate, which
  accused the author of a bypass that never happened. That is not hypothetical:
  it failed this repo's own PRs #185 and #187, and the accusation was wrong both
  times.

  Notes are per-object, so the ordinary case — one machine notes its commit, CI
  notes a different one — is a clean union. `PushNotes` now fetches, merges and
  retries once. A genuine conflict (two different records for the SAME commit) is
  **reported, not resolved**: auto-resolving would silently discard one side's
  record of a run that actually happened. The uncontended push is unchanged and
  does no extra fetch.

  **Upgrade to get the fix.** The binary your git hooks call is the one that
  writes notes, so a repo still running an older warden keeps losing them.

- **A note that reaches no remote now says so.** Publication stays best-effort in
  the gate path — a failed note must not block a developer whose push already
  happened (§9) — but it is no longer silent:

  ```
  provenance note written locally but NOT published: …
  This commit will read as ungated to everyone else until the note reaches the remote.
  ```

  Staying quiet about that was survivable while there was one writer.

## [0.23.1] — 2026-08-02

### Fixed

- **A `--attest-only` run that pushes nothing no longer exits "warden pushed".**
  The post-merge gate ran green in CI — all five steps against the merged tree —
  and the step still failed:

  ```
  warden: pushed ec0667e2aec1 to origin/main; local branch fast-forwarded
  ##[error]Process completed with exit code 3
  ```

  Both halves are false. `--attest-only` pushes nothing, and that SHA is a commit
  **GitHub** created on merge, which is the one case the mode exists for. Exit 3
  means "passed; warden performed the push, git must stand down", so the CI step
  failed, the publish step never ran, and the commit stayed unattested after a
  gate that passed.

  A passing attest-only run now exits 0 — there is no stale push to guard
  against — and reports what it did: `attested <sha> (--attest-only: nothing
  pushed)`.

  The two end-to-end tests around this assert the EFFECT (the branch does not
  move; the commit stops counting as a bypass) and both passed throughout,
  including on the run that failed in production. Neither asserted the interface
  a caller keys on. The new one does, and was verified to reproduce exit 3 with
  only the fix reverted.

- **`provenance-main.yml` installs the toolchain warden's own steps need.**
  Installing warden was not enough: `pre_push` is
  `[credentials, rebase, lint, security-scan, test]`, so on a bare runner `lint`
  reported `step/missing-toolchain` and warden refused to attest a step that
  never ran — the Blocker model working as designed. Go now comes from `go.mod`,
  with `golangci-lint` and `nox` pinned alongside a note that the canonical pins
  live centrally (#112). The nox install needs `GOTOOLCHAIN=auto`, scoped to that
  step: nox requires a newer Go than warden targets, and `setup-go` pins
  `GOTOOLCHAIN=local`.

  This duplicates the shared CI's work on every merge to `main`. That cost buys
  an attestation that re-ran the checks against the merged tree rather than
  taking another workflow's word for it; removing it needs warden to attest an
  EXTERNAL run, tracked in #177.

## [0.23.0] — 2026-08-02

**A version-number correction, and the CI signer.**

0.22.1 shipped a **breaking change as a patch**: it renamed `intact` to
`defective` in the audit JSON, the MCP `AuditOutput` and the axi payload, and
inverted what the value counts — the field now tallies the failures, not the
successes. `audit --format=json`'s per-commit `validated` changed meaning in the
same release, from "a note exists" to "the note attests this commit".

A consumer reading `intact` gets a silent break on what its version number
advertises as a routine patch. The code was right; the number was not. 0.23.0
carries the same tree so the semver signal matches what actually changed —
**if you pin warden's JSON output, read the 0.22.1 entry below, not this one.**

### Added

- **The CI signer joined `.warden.yaml`'s trusted roster** — the one genuine
  change since 0.22.1. `provenance-main.yml` shipped in 0.22.0 but refused to
  attest without `WARDEN_SIGNING_KEY`, on purpose: warden's signer mints a
  throwaway keypair when it finds none, so an unguarded run would have written
  notes signed by a signer that dies with the runner — commits reading as
  attested while trusted by nobody.

  The key is deliberately a dedicated one rather than a developer's. Had CI
  signed as the primary dev key, `doctor` could no longer distinguish "a human
  ran the checks locally" from "a runner attested the merge result", and those
  are different claims with different trust properties.

  It does not backfill: only commits merged from here on are attested. The
  existing unverified history stays as it is, which is correct — nothing ran
  checks on those trees in CI.

## [0.22.1] — 2026-08-02

Three fixes to commands that answered confidently and wrongly.

### Fixed

- **`warden mcp serve` no longer dies when it starts outside a repository.** It
  exited 1 before speaking a word of MCP, which over stdio reaches the user as
  "server exited" or "failed to connect" — the reason went to a stderr stream
  most clients discard, so the one piece of information needed was the one
  piece not visible. The working directory is the client's choice here, not the
  user's: it is whatever the editor or agent launched with, which makes landing
  outside a repository a likely first run rather than an unusual mistake.

  The handshake now completes, the tools list, and every call returns a
  sentence naming the directory and saying how to fix it. Nothing is pretended
  to work — each call fails, with `isError` set.

  Reaching the client needed the existing `errVisible` seam: the dispatcher
  flattens a raw handler error to a bare "internal error" before it leaves the
  process, which is right for a failure that might leak internals and wrong for
  a refusal the caller is meant to resolve. Without it the explanation landed
  only in the server's own log, where nobody looks. That was caught by driving
  a real MCP handshake against the built binary rather than by reading the code.

  `git.ErrNotARepository` is new, so the degraded surface is chosen by matching
  a sentinel rather than a message. Startup failures that are not "there is no
  repository here" still exit, because relaunching elsewhere would not fix them.

- **"verified" now means the note attests the commit, not merely that one
  exists.** `Counts()` reported every commit carrying a note as verified, with
  the failures relegated to a parenthetical. So a commit whose note does not
  attest it — one `warden verify` refuses outright — was counted as verified in
  the summary line, in `warden audit --format=json`'s `validated` field, and in
  the MCP/axi payloads an agent reads.

  That is the tool contradicting itself about the same commit, on the line most
  readers stop at. On this repo it was 7 of 88.

  `Counts()` now returns `(verified, defective, unverified)`, where unverified
  deliberately INCLUDES defective — `doctor` gates its exit code on it, and a
  repo whose notes no longer attest anything is exactly a repo that should be
  flagged. **Breaking for consumers:** the `intact` field is now `defective` in
  the audit JSON, the MCP `AuditOutput`, and the axi payload; it counts the
  failures rather than the successes, so a field that kept the old name would
  invert its own meaning. `audit --format=json`'s per-commit `validated` is now
  the attestation result rather than "has a note".

- **`fleet status` printed a summary that did not add up.** The new `Defective`
  bucket was tallied in the JSON but never rendered, so the human line accounted
  for 124 of 131 commits — the same shape as the dropped-bucket bug in 0.21.2,
  in the other direction.

  `TestGoldenFleet_BucketsAccountForEveryCommit` could not catch it: it reads the
  JSON report, which balanced. A new e2e now parses the RENDERED line and sums
  it, because that is the artifact people actually read.

## [0.22.0] — 2026-08-02

A minor rather than a patch, for one reason: **`warden verify <sha>` now exits 2
instead of silently verifying HEAD.** That was never intended behaviour, but it
was reachable, and anything scripted against it changes meaning — see the first
entry under Fixed.

The rest continues 0.21.2's theme. That release corrected what the bypass rate
*counted*; this one corrects what warden *claims*. A branch that was never pushed
is not a bypass, a rebased note is not tampering, and a commit the forge created
can now be attested rather than merely accused. On the fleet this was measured
against the rate went **26.6% → 3.9%**, and inspecting what survived showed every
one of the eleven remaining "bypasses" was committed by GitHub, not by a person
evading anything. `--attest-only` exists to close exactly that.

### Added

- **`warden run pre-push --attest-only`, and a post-merge CI workflow using it.**
  warden's gate is client-side pre-push, so it can only note commits it pushed.
  Anything the forge creates on its own — a GitHub squash-merge, a web edit, a
  merged Dependabot PR — is a new commit object warden never saw, and it lands on
  the default branch carrying no proof at all.

  Not hypothetical: on the fleet this was measured against, **every one of the
  eleven remaining "bypassed" commits across three repositories was committed by
  GitHub**, not by a person evading anything. The pre-push gate was never in that
  path and could not have been.

  `--attest-only` runs the configured steps against the merged tree and writes the
  note, but does **not** move or push the branch — pushing from CI would race the
  next human push and fail on a stale ref, and the branch is already published by
  the trigger. It refuses outright if a step rewrites the tree: the note binds to
  HEAD, so attesting a rewritten tree would claim the checks passed on a tree they
  never saw.

  `.github/workflows/provenance-main.yml` wires it to `push: main`. It skips
  commits that already carry a note (so it fires only for the forge-created gap),
  serialises against itself, and **refuses to attest when `WARDEN_SIGNING_KEY` is
  unset** — warden's signer mints a fresh keypair when it finds no key, so an
  unguarded run would write notes signed by a throwaway signer that dies with the
  runner. Those commits would read as attested while being signed by nobody
  trusted, which manufactures provenance rather than recording it.

  This is the SLSA model: the attestation of record is produced by CI, against the
  exact tree that landed, on infrastructure the author does not control. The
  long-lived signing secret is the weak part and is named as such — keyless OIDC
  (sigstore/Fulcio) is the right answer, still tracked as ADR-0002 Phase 2.5.

### Fixed

- **Commands no longer silently answer a question other than the one asked.**
  Every flag-parsing command discarded its leftover positional arguments, so
  `warden verify <sha>` parsed cleanly, verified **HEAD** instead, and printed

  ```
  validated a80e2707237a (…, chain-intact, signed by trusted 139e6eb9e261)
  ```

  for a commit the caller never named. That is worse than an error: the answer
  looks authoritative, it is about a different commit, and nothing in the output
  says so. It was found only by noticing that the SHA in the reply did not match
  the SHA in the request.

  All fourteen such commands now refuse an unexpected argument and name the flag
  the caller most likely meant (``did you mean `--commit <sha>`?``). `fleet
  status` is the deliberate exception — its positional arguments are the
  repositories to survey. `attest` already refused an unknown `--predicate` on
  exactly this reasoning; this extends the rule from flag values to arguments.

- **"TAMPERED" is no longer printed for two innocent causes.** It was rendered
  from a single boolean that folds three distinct failures together: no evidence
  recorded, a broken hash chain, and a note that is internally sound but
  describes a *different* commit. Only the middle one suggests tampering; the
  last is what a rebase or a squash routinely leaves behind.

  Each is now named for what it is — `TAMPERED (evidence chain broken)`,
  `UNBOUND (note describes another commit — history was rewritten)`,
  `NO EVIDENCE (note records no steps)`. On the repo this was found in, **all
  seven commits warden was calling TAMPERED were UNBOUND, and none had been
  tampered with.**

  The gate is unchanged: all three still fail `Attests`, and `verify` still
  refuses them. Only the accusation changed. The glyph went with it — those lines
  printed `✓ … TAMPERED`, which reads as a pass at a glance, and a glance is all
  most of them get.

- **A branch that was never pushed is no longer reported as bypassed.** warden's
  note is written by the PRE-PUSH gate. A branch with no remote-tracking ref has
  never reached it, so its commits carry no note for a reason that has nothing to
  do with anyone routing around anything — but `doctor` fell back to walking the
  local branch, found no notes, and called every commit a bypass.

  This is the same unevidenced accusation as the pre-span case fixed in 0.21.2,
  with a different missing signal: the absence of a note is evidence of a bypass
  only once warden had both the ABILITY and the OPPORTUNITY to write one. Such
  commits are now reported as **unpushed**, counted as neither verified nor
  bypassed.

  Measured on the fleet this was written against, it was 61 of 74 reported
  bypasses — one local-only repo, renamed away weeks earlier, with no remote at
  all — taking the rate from 26.6% to **4.7%**. A second repo moved from
  *unattributable* to *unpushed*, which is the more precise reading: "never
  pushed" is a definite fact about the branch, where pre-span provenance is an
  ambiguity, so it takes precedence.

  `Unpushed` is the sixth commit state, and the exhaustive partition test added
  in 0.21.2 did exactly what its comment promised — it failed until the new state
  was ordered against the other five, rather than letting it silently skew a
  number someone acts on.

- **The golden fleet no longer assumes every repo has a remote.** `newGoldenRepo`
  built a bare remote for every fixture, so the suite structurally could not have
  caught the bug above — the helper encoded an assumption instead of testing it.
  A no-remote fixture now covers that shape.

## [0.21.2] — 2026-08-01

Three corrections to one number: the bypass rate `doctor` and `fleet status`
report. On 0.21.0 and 0.21.1 it was wrong in both directions at once —
**inflated**, by calling gaps bypasses that warden had no evidence to call
anything, and **lossy**, by dropping a whole category of commit out of the
tally. Anyone acting on that number should re-run against this release.

### Added

- **A golden-fleet end-to-end suite.** Every provenance-classification bug this
  project has shipped had the same shape — the unit tests asserted the code did
  what its author intended, and the intent was what was wrong. Tests written from
  the same mental model as the code cannot catch a wrong mental model; what
  caught the earlier ones was running warden across real repositories and
  noticing a number that could not be true.

  The suite builds repositories to a KNOWN provenance shape — a multi-commit
  push, a real `--no-verify`, a never-gated history, a fully gated one — so the
  correct classification is known independently of what warden computes. It also
  asserts the buckets sum to the commit count, which is the invariant that
  catches a state added to the domain and forgotten in a report.

  It found the dropped-bucket bug below on its first run.

### Fixed

- **`fleet status` silently dropped span-covered commits.** The domain
  distinguishes five states; the rollup enumerated four. A commit a gated push
  published — no note of its own, vouched for by the span — fell into no bucket
  at all, so the buckets stopped accounting for the commits. On the fleet this
  was measured against, two commits were vanishing.

  Found on the first run of the new golden-fleet suite, which is exactly what it
  was built for: the type-level partition test could not catch it, because the
  hole was in the CONSUMER that has to enumerate every partition.

- **The commit states now partition.** `Covered`, `Reattestable`,
  `Unattributable` and `Bypassed` were each added separately as an independent
  predicate, and nothing forced them to be mutually exclusive — a commit both
  span-covered and tree-identical to a validated one satisfied two at once, and
  the fleet rollup sums the buckets, so it was counted twice. `markReattestable`
  no longer treats an already-covered commit as a gap needing repair, and a new
  exhaustive test asserts exactly one state holds across every combination of
  the underlying fields.

  This is the guard the three preceding state additions did not have. It is also
  what makes a fifth state safe to add: the test fails until the new one is made
  exclusive, rather than silently skewing a number someone acts on.

- **A gap is now only called a bypass when warden could have proved otherwise.**
  warden validates ONE tree per run, so the intermediate commits of a
  multi-commit push get no note — the span vouches for them. Spans arrived in
  v0.19.0. Beside an older note, an intermediate commit of a gated push and a
  real `--no-verify` are indistinguishable, because the distinguishing
  information was never recorded.

  `doctor` and `fleet status` called all of them bypasses. They are now reported
  as **unattributable** and counted as neither verified nor bypassed. On the
  fleet this was measured against, the bypass rate went from 52.6% to 27.0%, and
  one repo from 65.5% to 5.5% — turning a number that looked like systemic
  neglect into one that correctly identifies the single repo with a real problem.

  An unreadable or absent warden version is treated as pre-span: reporting a
  commit as unattributable when it might have been a bypass is a smaller error
  than accusing a perfectly gated push of going round the gate.

## [0.21.1] — 2026-08-01

### Fixed

- **`doctor` now honors a gated push span**, and so does `fleet status`. warden
  validates ONE tree per run — the tip's — so it deliberately writes no note for
  the intermediate commits of a multi-commit push, recording the span instead.
  `verify --range` has read that back since #86; `doctor` never did. A perfectly
  ordinary commit-commit-commit-push therefore reported its earlier commits as
  UNVERIFIED forever, and `fleet status` counted them as BYPASSED — inflating the
  one number that is supposed to trigger an intervention.

  Found by chasing a repo reporting 65.5% bypass whose gated and "bypassed"
  commits interleaved **ten seconds apart**; the un-noted one was the direct
  parent of the noted one. One push, two commits, one tree validated.

  `CommitStatus` now separates the three ways a commit can lack a note —
  `Covered()` (a gated push published it), `Reattestable()` (a squash-merge
  unbound it), and `Bypassed()` (it really did go round the gate) — and only the
  last is counted. A covering note must itself attest its own commit, exactly as
  in the range gate, so a span is never a cheaper path to "verified" than a note.

### Changed

- **The README leads with what warden proves, not what it is.** It opened with
  "a configurable git commit/push gate", which is accurate and reads as
  husky-with-extras — the category, not the claim. The differentiated thing
  (a signed, hash-chained note that lets CI skip re-running checks, and makes an
  agent's own attribution record tamper-evident) was buried below the fold.

  Now it opens on the three questions warden can answer about a commit *and
  prove to someone who was not there*, adds a section positioning gittuf,
  sigstore, SLSA and Agent Trace as things warden composes with rather than
  competes against, and states plainly why warden does not claim
  `slsa.dev/provenance`. Every claim in the new text was checked against shipped
  code before it went in.

### Removed

- **Six dead nox baseline entries.** Five were the SEC-163 false positive on Go
  method calls, baselined in #158 when suppression was the only option; the rule
  was fixed upstream the same day (nox-hq/nox#432, released in 1.25.1) and the
  fleet moved to it, so the suppressions match nothing. The sixth is a DATA-001
  on a fixture email that 1.25.0 stopped reporting. Pruned rather than left: a
  suppression for a finding that no longer exists is indistinguishable, to the
  next reader, from an accepted risk.

## [0.21.0] — 2026-08-01

Provenance the rest of your tooling can read: agents can interrogate the gate,
notes can be signed with an SSH key, and a fleet-wide view says how much of it
is actually enforced. Plus a security fix to the installers and a round of
coverage work on the things the numbers were hiding.

### Added

- **Warden's provenance is now readable by agents** (#144). The MCP/axi surface
  was three working tools against eighteen CLI commands, so an agent could
  *execute* the gate but never *interrogate* it — the single most useful question
  warden answers, "is this commit validated?", had no agent-facing answer at all.
  `verify`, `verify_range`, `doctor`, `audit` and `status` are now exposed on both
  surfaces, marked read-only, and need no trust opt-in: that checkpoint exists to
  stop arbitrary shell from an untrusted `.warden.yaml`, and reading a note cannot
  do that. No new service logic was required — every operation already existed;
  only the adapter was missing.

- **A per-repository trust grant** (#144), `warden trust add|list|remove`.
  `WARDEN_MCP_ALLOW_RUN=1` authorized a *process*, not a repository, so an MCP
  server trusted for one checkout stayed trusted for every repo it was later
  pointed at — including one cloned minutes afterwards. The same fix git made
  with `safe.directory`. The env var remains for containers and CI, where there
  is no persistent config dir and the workspace is disposable.

- **Findings carry their remediation** (#146). `domain.Finding` and
  `stepsdk.Finding` gain `Rule`, `Why` and `Fix{Command,Patch}`, all optional and
  omitted when unset. A failed gate becomes read → fix → re-run instead of
  guess → re-run. Populated where warden already knew the answer and only said it
  in prose: the install command for a missing toolchain, `--allow-parallel-runners`
  for lock contention, the `timeouts:` key. Fixes are advisory — a step cannot
  escalate itself into a tree write by attaching a patch.

- **Runs are asynchronous over MCP** (#149). `run_trigger` returns immediately
  with a `run_id`; `run_status` reports finished steps and then the verdict.
  A five-minute test step was a five-minute silent tool call that most clients
  timed out on. Measured: `run_trigger` returns in 0.03s against a step that
  sleeps 2s. `phase: complete` means the run finished, not that the gate passed;
  a pipeline that could not run at all reports `errored`, which is a different
  thing from a rejected change.

- **`warden fleet status`** (#150) — gate coverage and **bypass rate** across many
  repositories. A gate that is routinely bypassed protects nothing *and* removes
  the signal that it ever ran, and `doctor` answers that one repo at a time, which
  is exactly the granularity at which fleet-wide drift stays invisible. Bypassed
  deliberately excludes squash-merge gaps (reported as reattestable) — counting
  them would inflate the number that is supposed to trigger an intervention.

- **`warden attest --predicate vsa`** (#147) emits a SLSA Verification Summary
  Attestation. A warden note already says "a verifier ran a policy against this
  and here is the result", which is what a VSA says — one layer earlier than
  SLSA's artifact-level definition. Verified levels are warden-namespaced on
  purpose: warden does not produce a SLSA build level and will never claim one.

- **Signing with an SSH key** (#155), `signing.signer: ssh`. Warden's own key is
  per-machine and means nothing to anyone else, so a `trusted_keys` roster had to
  be hand-maintained with no way to check an entry against any identity system.
  An SSH key is one a forge already publishes and can revoke, and `ssh_key`
  defaults to git's `user.signingkey` — so a repo already signing commits needs no
  warden-specific configuration. Signatures are namespaced `warden-provenance`, so
  one can never be replayed as a git commit signature or the reverse.

- **Agent Trace notarization** (#156), `agent_trace.path`. Every Agent Trace
  implementation is a self-report by the agent that wrote the code. Warden
  notarizes instead: it hashes the record at gate time and binds that digest into
  the signed note, so rewriting a `contributor: ai` range as `human` afterwards is
  detectable. Deliberately not schema-validated beyond the fields that identify a
  trace — the RFC is a draft and will move, and failing gates over a spec change
  would be worse than notarizing a record warden does not fully understand.

- **`signing.required`** (#151) refuses to write an unsigned note instead of
  degrading silently. Signing was already optional by accident — three paths left
  a note unsigned and none of them said so, and a repo could accumulate unsigned
  notes for months before a CI `--require-signed` started failing. The degrade is
  now announced with its reason whatever the setting.

- **`warden import` reads `.pre-commit-config.yaml`** (#144), the largest
  installed base warden migrates from. It maps to `pre-commit run` rather than
  reconstructing each hook's command: those hooks execute in environments
  pre-commit provisions, so a "faithfully reconstructed" command would name a
  binary that is not on PATH.

- **Build caches survive the worktree** (#153). A worktree holds tracked files
  only, so a compiled language rebuilt from scratch on every gated push. Measured
  on a six-crate Rust workspace, the real gate went from 86s to 4s. It is a
  redirection, not a copy: a compiler writes to its cache and hardlinks share
  inodes, so copying one could corrupt the developer's live cache.

- **`internal/tui` and `stepsdk` are now enforced by a coverage minimum**
  (#157). Neither belonged to any domain, so no minimum applied to either — the
  gate reported "all 7 domains pass" while 204 statements sat outside every
  policy. Both were healthy (83.0% and 86.4%) but nothing held them there, and
  `stepsdk` is the public SDK third-party step binaries compile against.

  Found by the unmatched-directory warning added in coverctl#127, on its first
  run. `main.go` is excluded rather than given a domain: two statements handing
  off to `cli.Run` belong to no domain by design, and excluding it keeps a
  future warning meaningful instead of routine.

- **A per-file coverage floor the domain average cannot hide** (#154). The
  domain minimums are the quality bar; this is the smoke alarm for the failure
  they structurally cannot see. `internal/infrastructure/kernel/subprocess.go`
  sat at 0% — every one of its six functions — inside an `infrastructure`
  domain reporting 87%, and `internal/infrastructure/forge/gh.go` did the same
  before it. Both passed the gate for months.

  Demonstrated rather than asserted: zeroing a small file's coverage leaves
  `service` at 83.2% PASS and the whole check exiting **0** without the floor,
  and exiting **1** with it. 71 files are governed at a 50% minimum, the lowest
  currently at 61.5%.

  `internal/cli` and `internal/mcp` are deliberately excluded. Their command
  entry points block on stdio or a server loop (`cmd_mcp.go` is 23%), so a
  per-file floor there would measure how testable a `main()` is rather than
  whether the logic is tested — and coverctl's `exclude:` would have dropped
  them from domain coverage too, inflating it. Their 80% domain minimum still
  applies.

- **The shipped installers are now covered by the Go suite** (#148),
  `scripts/version_guard_test.go`. It executes the real scripts — a test
  asserting a copy of the regex against itself would pass forever while the
  shipped script drifted, which is how this class survived. `pwsh` is
  preinstalled on GitHub-hosted runners, so `install.ps1` is exercised in CI
  despite CI being ubuntu-only; locally it skips unless PowerShell is present,
  which is precisely why nothing in the repo had ever run it.

  That skip is a convenience locally and a *failure* under `CI`. `install.ps1`
  is the one installer no other job can execute, so a silent skip there would
  leave its guard permanently unverified while the suite still reported green —
  the same shape of hole that let the flaw survive.

- **The `gh` forge adapter is covered end to end** (#142), 34.7% → 100%. Its
  untested paths were the ones that matter: `gh pr view` can exit 0 while
  describing no PR, an empty base must omit `--base` rather than pass it empty,
  a PR comment falls back to a fresh post when there is none to edit, and
  `gh pr checks` exits non-zero precisely when checks fail or are pending — so
  its JSON is read regardless of exit code.

### Changed

- **A push warden performed itself now exits `3`, not `1`** (#144). That case is a
  *success* — the commits are on the remote — and it shared an exit code with "the
  gate rejected your change", making the most common successful outcome
  indistinguishable from a rejection. Git does not propagate a hook's exit status,
  so this is for what calls warden directly: retry wrappers, CI, and the agent
  surfaces. **If you have a wrapper keying on `1`, treat `3` as success.**

- **`blocker` and `retryable` reach the agent surfaces** (#146). The domain has
  distinguished "the machine was not ready" from "your change is wrong" since the
  exit-code split; the agent surfaces dropped it, leaving an agent to infer
  whether to retry by parsing English.

- The CI-gate pin example is documented against a pin that will not rot (#139),
  and `actions/checkout` is bumped to v7.0.1 (#138).

- **Every module warden builds against is current** (#143). Ten bumps, two of
  them direct — `mattn/go-isatty` to v0.0.24 and `go.klarlabs.de/statekit` to
  v1.12.0 — plus `logr`, `runewidth`, `x/net`, `x/sys`, `x/text`, `x/exp`,
  `genproto` and `grpc`. No source change was needed. `go list -m -u all` still
  reports modules behind, and that is correct rather than work left undone:
  `go.sum` hashes the whole module graph, so it lists modules that reach warden
  only through other modules' requirements and are never compiled in.

### Removed

- **44 dead entries pruned from the nox baseline** (#145), which was written in
  July against nox 1.7.1 and had drifted badly by 1.24.0: two thirds of it
  matched nothing in a current scan, including 28 `high` and 2 `critical`
  suppressions for findings that no longer exist. Dead suppressions are not
  inert — they make the baseline unreadable, and a reviewer cannot tell an
  accepted risk from a fingerprint that rotted.

  The 18 findings added in their place were each read before being accepted
  rather than bulk-approved: fake SHAs and fixture email addresses in
  `_test.go` files, plus `workflow_dispatch` on the release workflow, which is
  deliberate and documented in the workflow itself.

  The one `high` the baseline carries — `TAINT-006`, `WARDEN_VERSION` reaching
  `Invoke-WebRequest` in `scripts/install.ps1` — was re-examined here and kept,
  then **fixed outright in #148 above**. Its entry is retained because a taint
  analyzer cannot see that a regex constrains the value, so it now suppresses a
  mitigated flow rather than an accepted one.

- **Three stale release-notes files** (`docs/release-notes-v0.6.0.md`,
  `v0.7.0`, `v0.7.1`) from thirteen releases ago. Nothing linked to them, no
  release since 0.7.1 produced one, and their content is in this file.

### Fixed

- **An SSH-signed note reported an empty signer** (#155). `SignerFingerprint`
  called the ed25519 fingerprint function unconditionally, so the note was
  verifiable but impossible to pin or roster — which removes the only reason to
  sign with an SSH key.

- **Five doc comments described the wrong function** (#141). Inserting a
  function between an existing comment and its declaration leaves the comment
  behind, silently rebinding it to whatever now follows. `Worktree.Remove` came
  off worst: its doc was cut mid-sentence onto `HeadSHA` above it, and `Remove`
  itself was left holding the orphan fragment `// block removal.` The same
  drift put `GH.Checks`'s doc on `GH.Comment`, a stale `Push` paragraph on
  `Repo.ApplyPatch`, a duplicated opener on `remoteTrackingSHA`, and
  `Runner.result`'s doc on `pushedMessage`. Four of the five are exported, so
  the wrong text was what pkg.go.dev served.

  `gofmt`, `go vet` and `golangci-lint` were all silent throughout: nothing is
  syntactically wrong with a comment in the wrong place. golangci-lint excludes
  staticcheck's doc-comment-form checks by default, so `ST1020`/`ST1021`/`ST1022`
  are now enabled — `ST1020` flagged exactly these and nothing else, so the
  guard against a recurrence costs no ongoing noise.

- **A stray `data/` cache directory is now ignored**. Tooling run from the repo
  root writes a durability cache there. Nothing in warden produces it, but
  leaving it untracked-and-unignored parked it permanently in `git status`,
  where an `-A`-style stage would sweep it into a commit.

- **Test isolation for `WARDEN_ALLOW_DISCARD`** (#140). The override leaked out
  of the push that set it and into the gate's own `go test` step, failing the
  guard's tests — an env override asserting *absence* has to clear the variable
  explicitly.

### Security

- **Two nox findings resolved** (#158, #155). An entropy rule flagged the Go
  expression `domain.PrePush.ConfigKey(` as a possible secret key, and
  `GO-2026-5932` surfaced once `x/crypto` became a direct dependency for SSHSIG
  verification. Both are baselined with a recorded reason rather than reworded:
  the first is a method call that cannot be renamed for a scanner's benefit, and
  the second is unreachable — `x/crypto/openpgp` is not linked, govulncheck
  confirms it, and no fixed version exists because the advisory is that the
  package is unmaintained by design.

- **`WARDEN_VERSION` could redirect an install to another GitHub repository**
  (#148). All three installers interpolated the version straight into the
  download URL, so a value of `../../../../someone/else/releases/download/v1`
  traversed out of this repo's path: both the archive *and* `checksums.txt`
  then resolved to `github.com/someone/else`. The checksum step could not catch
  it, because it verified the download against a `checksums.txt` fetched from
  the same redirected base — confirming the attacker's file matched the
  attacker's digest. The host stays pinned to `github.com` by the literal URL
  prefix, so this is a wrong-repository fetch rather than an arbitrary-origin
  one, and reaching it requires control of the environment the installer runs
  in. It should still never have been reachable.

  All three now validate the version against a release-tag pattern before it
  touches a URL, after the `latest` lookup so the resolved tag is checked too:
  `scripts/install.sh`, `scripts/install.ps1` and
  `.github/actions/install-warden.sh`.

  Two anchoring traps were found while testing the fix rather than after
  shipping it. `grep` matches line by line, so `^…$` accepted `v0.20.4\nid` on
  its first line while the second still reached the URL — the shell guard
  therefore rejects the character alphabet before checking the shape. And .NET's
  `$` also matches before a trailing newline, so the PowerShell guard anchors
  with `\z`.

## [0.20.4] — 2026-07-27

A single fix, to the one warden command that was editing your config badly.

### Fixed

- **Toggling a hook no longer reflows the whole config** (#134). `warden hooks
  enable` rewrote formatting it had no business touching: a blank separator
  line was dropped and the aligned trailing comments on `trusted_keys` were
  collapsed to single-space. The intent was already right — `SetHooks` edits
  the YAML node tree rather than re-serializing the config, precisely so
  comments survive — but `yaml.Node` round-trips comments and *not* blank lines
  or intra-line spacing, so the closing re-encode reflowed the document anyway.

  The hook values are now spliced directly into the original bytes, and a
  toggle that changes nothing does not write at all — re-pinning hooks after an
  upgrade is exactly that case, and an identical write still bumps mtime for
  every watcher and build cache. Configs that predate the `hooks` block, or use
  flow style, still route to the node encoder: reformatting is an acceptable
  cost when the alternative is failing to record the setting.

## [0.20.3] — 2026-07-27

Two gates stop refusing work they should have allowed, and the release re-drive
gets the fix 0.20.2 claimed but did not deliver.

### Fixed

- **The scanner version check now judges drift by its effect, not by the version
  string** (#131). The check refused to scan the moment the local binary
  differed from the version CI pins. The reasoning was sound — a scanner that
  renumbers rule ids between releases invalidates every baseline fingerprint at
  once — but it asserted a *proxy*, and the proxy is wrong far more often than
  it is right: releases mostly do not renumber rules. Measured on one repo,
  same tree, same committed baseline, nox 1.17.0, 1.20.0 and 1.22.0 all
  produced 0 findings and 969 suppressed. Identical. Every push in between was
  refused for a harm that was not occurring.

  It was also unsatisfiable in practice. The scanner is brew-installed and
  auto-upgrades — it moved 1.20.0 → 1.22.0 during a single working session, an
  hour after the pin had been bumped to match. The only ways past were to
  hand-install a version-matched binary or to bump a pin that drifts again by
  morning. A gate that cannot be satisfied is a gate people escape with
  `--no-verify`, which also disables the tests and the security scan — leaving
  the tree *less* protected than not having the check at all.

- **The discard guard now has a proportionate override** (#124). Refusing a
  force-push that would delete remote-only commits is right, but its only
  escape was `git push --no-verify` — which skips test, lint *and*
  security-scan and writes no provenance. A guard whose sole escape hatch is
  the nuclear one teaches people to reach for the nuclear one, so the scan
  stops running exactly on the branches that just absorbed someone else's
  changes. `WARDEN_ALLOW_DISCARD=1` now bypasses **this check alone**, names
  the commits it force-pushed over, and leaves every other step running. It is
  an environment variable rather than a flag because the developer types
  `git push` — warden runs as the hook and has no command line of its own. It
  deliberately does **not** override `push.force: never`, which is a repo
  policy decision rather than a per-push safety check.

- **A re-driven release now actually replaces its artifacts** (#129). 0.20.2
  claimed #125 had made the re-drive idempotent. It had not: `release.mode` governs the
  release *notes* (`keep-existing`/`append`/`prepend`/`replace`), while the
  uploaded *assets* are governed by a separate `replace_existing_artifacts`
  key. Only the first was set, so the v0.20.2 re-drive failed identically to
  v0.20.1 — `422 already_exists` on every asset, before reaching the homebrew
  step it was re-driven for. Both keys are set now.

  The claim in 0.20.2 below is left as written rather than rewritten, since it
  describes what was believed at the time; this entry is the correction. This
  release is what proves it: a `workflow_dispatch` re-drive reads the config at
  the *tag*, so v0.20.2 could never have exercised the fix.

### Documentation

- **The README installs from the org tap, and trusts it first** (#132). The
  documented install pointed at `felixgeelhaar/tap`, whose copy of the formula
  was removed when the casks moved to the org tap — it still resolved only via
  a `tap_migrations.json` redirect, one deprecation away from breaking. And
  Homebrew refuses to load a cask from a third-party tap it has not been told
  to trust, so the command as written failed outright on any machine that had
  not already trusted this one. That gate arrived *with* the move to the org
  tap, and its error explains the refusal without explaining the move.

## [0.20.2] — 2026-07-26

Fixes a gate deadlock that could make a branch unpushable through warden, and
completes the tap move 0.20.1 was cutting the ground for.

### Fixed

- **The push guard no longer refuses your own rebased commit** (#127). A branch
  that went `BEHIND`, was replayed by warden's own pre-push `rebase` step, and
  then pushed could be refused as *"push would discard commits that exist only
  on the remote"* — naming a commit you wrote. The advice it printed, `git pull
  --rebase`, could not help: the next push rebases again and reproduces the
  divergence, so the branch became unpushable and the only way out was `git push
  --no-verify`, a bypass with no provenance — the precise outcome
  `push.force: lease` exists to prevent.

  The guard asked `git cherry` whether the remote's copy had a patch-equivalent
  locally. patch-id ignores hunk line numbers but **not** the context lines
  quoted around a hunk, so a base commit editing anything within three lines of
  your change moves the patch-id while leaving the change itself untouched.
  Adjacent edits are ordinary, so this fired often rather than rarely — #125,
  landing directly above the cask block, is what triggered it here.

  When patch-id cannot match, a commit is now treated as yours to replace only
  if it was once reachable from this branch locally (its reflog) **and** is
  committed by you. Either test alone is too generous: the reflog would let a
  colleague's commit be discarded after you pulled it in and dropped it during
  an interactive rebase, and the identity says nothing about whether the commit
  was ever on this branch. Anything unreadable — no reflog, no configured
  identity — leaves the commit reported, because refusing to force is the safe
  direction.

  The pre-existing test for this path rebased an **empty** commit, whose
  patch-id cannot diverge, so it passed either way. The new one rebases a real
  change across an insertion inside its context window, and asserts the
  patch-ids actually diverge so the scenario cannot silently stop reproducing.

- **A re-driven release no longer dies before it reaches the step it was
  re-driven for** (#125). `release.yml` has `workflow_dispatch` precisely so a
  release whose brew push failed can be re-run without re-tagging, but with
  goreleaser's default mode every asset was re-uploaded and the run died on
  `422 already_exists` before reaching the homebrew step — so the recovery path
  could never recover. `release.mode: replace` makes it idempotent. Note the npm
  job is still not: it refuses with *"cannot publish over the previously
  published versions"*, which is correct for a re-drive and harmless, but it
  means a re-driven run still ends red.

### Changed

- **The cask publishes to `klarlabs-studio/homebrew-tap`** (#126). warden is a
  klarlabs-studio repo and the tap credential is a klarlabs-studio org secret,
  but the cask was published to a personal tap that secret cannot reach. That is
  the other half of the history recorded in 0.20.1: consolidating onto one org
  secret fixed the credential living under three names, and left the
  *destination* outside the credential's scope. Existing
  `brew install felixgeelhaar/tap/warden` users are carried over by a
  `tap_migrations.json` entry in the old tap.

## [0.20.1] — 2026-07-26

No user-facing change. warden behaves identically to 0.20.0; this release
exists to carry internal quality and release-plumbing work, and to prove the
rotated Homebrew tap credential end to end after 0.19.0 shipped with a 401 and
0.20.0 with a 403.

### Changed

- **Adopted the two linters warden was missing** from the org's golden
  `golangci.reference.yml`, `errcheck` and `unparam` (#121). 54 findings, no
  bugs — the one that looked dangerous, an unchecked `f.Close` after a write in
  `writeTarFile`, was already correct because the function returns a checked
  `f.Close`. 46 unchecked returns are now explicit at the call site rather than
  suppressed by configuration.
- **`remoteTrackingSHA` no longer claims a failure mode it does not have.** It
  returned `(string, error)` with an error that was always nil, so two callers
  carried conditions that could never be false and a `return false, err` that
  could only return nil. It returns a plain string now. Behaviour is unchanged;
  the signature stops lying about it. Similarly `runStdin` returned combined
  output no caller read, and `exitForBlocker` took a parameter every call site
  set to `1`.
- **The scanner version-drift check now resolves the central nox pin** (#119).
  warden's nox version is pinned once in the shared reusable workflow, so
  scanning this repo for a pin found nothing and the check was silently inert
  here. `security_scan.pin_file` names where that pin lives.
- **The release workflow reads the tap credential from an org secret** (#122).
  The same credential previously lived under three names across the repos
  publishing to the tap, so rotating it meant updating all of them and missing
  one stayed silent until that repo's next release.

### Documentation

- **Closed the 0.18.x gap in this changelog** (#120). Seventeen released
  versions had no entry, so the history read as truncated between 0.19.0 and
  0.17.0. They were all npm OIDC trusted-publishing iteration plus two
  dependency bumps — recorded as one entry rather than seventeen empty ones.

## [0.20.0] — 2026-07-25

### Fixed

- **`warden init` no longer rewrites an existing config.** Authorship was
  inferred from the *parsed* config — "has rules or commands" — so a policy
  built entirely on built-in steps read as "no config" and was regenerated from
  defaults. A `.warden.yaml` setting `steps:` and `trusted_keys:` but no
  `commands:` had its steps reset **and its trusted-signer roster emptied**,
  silently dropping the repo from trusted-signed to attested depth. That is the
  one config whose loss is a security change rather than an inconvenience, and
  the function's own doc comment already promised it "never rewrites the file".
  Whether a file exists is no longer deduced from its contents.
- **A failed step's output survives.** The TUI inlined a finding's entire
  message into a frame that is redrawn in place, so a failing `go test` made the
  frame taller than the terminal and everything above the last screenful was
  lost — leaving the tail, often the bare word `FAIL`, with the failing package,
  test name and assertion gone. Without a test name an intermittent test is
  indistinguishable from an environment problem or a real failure that happened
  to clear, so the only available response was to retry until green: the exact
  habit a gate exists to prevent. The frame now previews a finding (keeping the
  *head*, where a test failure names itself) and a failed run reprints its
  findings to stdout after teardown, matching what the non-interactive path
  always did.
- **A reusable workflow's input `default:` is read as a scanner pin.** Only
  scalar values were read, so warden could see a caller that *overrode* a pin
  but never the definition that *set* it.

### Added

- **`security_scan.pin_file` accepts a cross-repository reference**, for a fleet
  that pins its scanner once in a shared reusable workflow:

  ```yaml
  security_scan:
    pin_file: my-org/.github/.github/workflows/go-ci.yml@main
  ```

  The version-drift check searched only *this* repo's workflows, so it no-opped
  for exactly the repos that followed the advice to centralize the pin. This
  names **where** the pin lives, never what it is — there is still one copy of
  the version, in the workflow that already defines it. Resolution is bounded by
  a 3s timeout and cached for an hour, and every failure (offline, 404, moved,
  malformed) degrades to "no pin found" rather than failing a push.
- **`warden status` reports an inert scanner version check.** Silence used to
  mean both "checked, the versions agree" and "found no pin, compared nothing".

### Changed

- warden's own gate runs the `credentials` step, and its provenance `gate` check
  is now required — the three defects that made it fail on legitimate PRs
  (0.19.0) are fixed.
- Release plumbing: a brew-cask failure can no longer strand the floating `v0`
  tag, the release workflow can be re-driven with `workflow_dispatch`, and the
  tap credential has one name instead of two.

## [0.19.0] — 2026-07-25

### Added

- **A provenance note covers the span its push published, not just the tip.** A
  run writes one note, on `HEAD`, so an ordinary commit → commit → commit → push
  left the earlier commits reading `UNVERIFIED` forever while
  `warden verify --range` demanded a note on every one — the range gate was
  checking for provenance the gate never produces. Attesting each commit
  individually would be a lie (a run validates one tree, the tip's; the
  intermediate trees were never checked out), so the note now records the span
  `(covers_from, commit_sha]` *inside the signed payload*, and `verify --range`
  reads it. A covering note must clear the same signature and trust bar it is
  being used to satisfy, the span is bounded by real git history rather than by
  what the note claims, and a commit outside every trusted span keeps its
  failure. `verify --range` reports how many commits passed by span rather than
  by their own note. Closes #86.
- **`push:` config block** — `force: lease` (default) or `never`. Warden performs
  the push itself, and git's pre-push hook is handed no signal that you typed
  `--force`, so a rebased branch could not be pushed through the gate at all; the
  only way out was `git push --no-verify`, which skips the gate and writes no
  provenance. Warden now detects the rewrite and decides by policy. Closes #85.
- **`secrets` step** — refuses a change in which a tracked file the change
  touched carries a live credential. Narrow on purpose (changed files only,
  high-confidence shapes; `${VAR}` placeholders never match) because a false
  positive is a wall in front of an unrelated commit. Findings name file and line
  but never echo the value.
- **`warden reattest --all [--branch b]`** sweeps a branch from the adoption
  point and closes every recoverable squash-merge gap in one pass, applying
  exactly the same trust rules as the single-commit form. `doctor` and `audit`
  now read `UNVERIFIED (reattestable from <sha>)` where a validated
  tree-identical commit exists, so a recoverable binding gap is distinguishable
  from a genuinely unchecked commit. On warden's own `main` this recovered 19 of
  the unverified commits. Closes #76.
- **`security-scan` gates on the diff, not the repo's absolute state.** When the
  step's command is a nox scan, warden now reads the scan's `findings.json` and
  fails only on findings absent from the merge-base; pre-existing ones are
  reported as a counted warning. Gating on total state meant an unrelated
  one-line change inherited the repo's whole backlog as a precondition — across
  a fleet rollout, five repos had a finished config commit blocked by 7/16/21/44/71
  pre-existing findings, and the gate was red in 5 of 7 repos sampled while
  commits kept landing, i.e. it was being bypassed with `--no-verify`. A
  routinely bypassed gate protects nothing and removes the signal that it ever
  ran. `security_scan.mode: total` keeps the old strict behavior for a repo that
  has reached zero. Closes #87.
- **Warden refuses to scan on scanner version drift.** A scanner that renumbers
  rule IDs between releases gives the same hit a different fingerprint, so every
  committed baseline entry stops matching at once. One repo pinned `NOX_VERSION:
  1.3.0` in CI while developers ran 1.15.0: none of its 729 baseline entries
  matched, CI reported 240 phantom criticals, and every release failed for a
  month because the job only ran on tags. The step now reads the pin out of
  `.github/workflows/*.yml` (a single source of truth — not a second copy in
  `.warden.yaml`) and fails at pre-push with both versions and the pinning file
  named. A baseline matching *zero* current findings is likewise reported as
  drift rather than as hundreds of new criticals. Opt out with
  `security_scan.version_check: false`; point at one workflow with
  `security_scan.pin_file`. Closes #88.
- **`security_scan:` config block**: `mode` (`delta` default / `total`), `base`,
  `version_check`, `pin_file`. It inherits through `extends:`, and a child config
  cannot relax an org base's `total` to `delta` — the same "a child may add
  strictness, never drop it" rule `writes:` and `trusted_keys:` already follow.
- **`credentials` step: a push can no longer carry a secret out of a tracked
  file.** New built-in step, on by default at pre-push, that reads the files the
  change touched and refuses the push when one holds a live-looking credential
  (prefix-tagged GitHub / npm / AWS / Slack / Stripe / OpenAI / Anthropic /
  Google tokens, and PEM private keys). It closes a trap the gate itself was
  creating: a JS step fails for want of dependencies, installing them needs
  private-registry auth, and `npm config set …_authToken "$(gh auth token)"` —
  the command every guide reaches for — writes a live token into `.npmrc`, a
  file most repos *track* with a `${NODE_AUTH_TOKEN}` placeholder in it. The
  path of least resistance out of a red gate ended in a staged credential.
  Matches are redacted in the output; lines deferring to a variable
  (`${NODE_AUTH_TOKEN}`, `{{ secrets.X }}`) and obvious dummies
  (AWS's documented `AKIA…EXAMPLE` key) are not findings. Deliberately shallow — changed
  files only, issuer prefixes only, no entropy heuristics — because a check that
  cries wolf gets deleted. For real coverage add `warden recipes gitleaks`; to
  opt out, leave `credentials` out of `steps.pre_push`. Note the upgrade order:
  an *explicit* `steps.pre_push` list naming `credentials` is a hard error on a
  warden that predates this release ("define commands.credentials … or install
  warden-step-credentials"), so upgrade the binary before adding the name.
  Repos that don't pin `steps` pick it up automatically with the new binary.
  (#91)
- **Distinct exit codes for a gate that never ran.** `75` (`EX_TEMPFAIL`) when a
  step was blocked by another process's lock — retry later — and `78`
  (`EX_CONFIG`) when its toolchain or dependencies are not installed, where
  retrying is pointless. Previously everything collapsed onto `1`, which on
  pre-push *already* means both "passed and pushed" and "failed", so no wrapper
  could tell a lock it should wait out from a verdict it must not retry.
  (#90, #91)

### Changed

- **A successful pre-push now exits 0.** Warden performs the push itself and
  used to fail the hook on purpose, so every successful push ended on
  `error: failed to push some refs` and a non-zero status — automation read
  success as failure, and warden had to print a disclaimer telling people to
  ignore the next line, training them to ignore `error:` from a gate. When
  nothing rewrote the branch and no force is needed, the push git already has
  queued *is* warden's push, so warden now stands aside and lets git report the
  real outcome. It still pushes itself (and still exits non-zero, with the
  disclaimer) when a step rewrote the branch — git would otherwise publish the
  unvalidated pre-fix commit — or when a force is needed, or when a PR is to be
  opened. **If you script `warden run pre-push` or the hook's exit status, this
  is a contract change.** Closes #89.
- **`rebase` targets the branch's integration base, not its own remote ref.**
  It rebased onto `@{upstream}`, which is right until the branch is rewritten:
  after a local rebase onto an updated `main` — the standard way to satisfy
  "head branch is not up to date with the base branch" — `origin/<branch>` still
  holds the commit just replaced, so `origin/<branch>..HEAD` contains *main's*
  commits and the step replayed main onto the superseded tip, failing on main's
  own conflicts and refusing a push that was never wrong. It now resolves
  `pr.base` → the remote's default head → an `@{upstream}` pointing elsewhere,
  and never the branch's own ref. Note this also means the step *runs* on a real
  pre-push for the first time: warden seeds a detached worktree, where
  `@{upstream}` never resolved, so it had been reporting "no upstream, skipped"
  throughout. Closes #102.


- The base scan is cached per base commit under the repo's git dir, so a repo
  with a standing backlog does not pay for re-scanning an unchanged base on every
  push. Any command whose report warden cannot read (`make audit`, `npm audit`, a
  nox invocation that sets its own `-output`/`-format`) keeps the previous
  run-it-and-check-the-exit-code behavior, as does any case where the report,
  the base ref, or the base scan is unavailable — the step degrades toward
  failing, never toward passing.

### Fixed

- **Security: a range gate read its trust roster from the head it was checking.**
  `warden verify --range` resolved `trusted_keys` from the working tree — the PR
  head under gate — so a change could add its own key to `.warden.yaml` and
  self-certify. The roster is now resolved from the range's **base** ref (the
  trusted side) and a malformed base roster fails closed. Separately,
  `reattest` carried provenance from any self-verifying note, letting an
  untrusted note pushed for a tree-identical commit be laundered into a
  locally-trusted re-attestation; the source must now also be signed by a
  trusted key.
- **Security: two known CVEs in indirect dependencies.** `google.golang.org/grpc`
  → v1.82.1 (GHSA-hrxh-6v49-42gf, high) and `golang.org/x/text` → v0.39.0
  (GO-2026-5970, flagged reachable).
- **`warden reattest --push` publishes even when it writes nothing.** The push
  was gated on *this* invocation having written a note, so the obvious two-step
  workflow — sweep, inspect, then publish — left every note local while the
  command reported success. Found by using it: 19 notes stayed local and the
  remote notes ref sat 20 commits behind. `--push` now means "make the remote
  match". The single-commit form had the same trap on its already-noted path.
- **A gated push no longer deletes a colleague's commits.** With
  `push.force: lease`, warden force-pushed whenever the remote tip was not an
  ancestor of the local branch — a test that cannot tell "I rebased my own
  commits" from "someone else pushed to this shared branch". The second case
  silently destroyed their work, and `--force-with-lease` did not catch it: the
  lease only asserts the remote has not moved since your last fetch, so once you
  have fetched their commit the lease is satisfied and the push deletes it.
  Reproduced against a real remote — a colleague's commit and its file vanished
  from the branch with no warning. Warden now compares patch-ids (`git cherry`)
  before forcing and refuses when the remote carries work with no equivalent in
  your history, naming the commits at risk and pointing at `git pull --rebase`.
  A branch rebased onto an updated base still publishes exactly as before: the
  remote holds only your own pre-rewrite commits, which are patch-equivalent, so
  nothing is at risk. An unreadable comparison refuses rather than guesses.


- **A step that never ran is no longer reported as a step that failed.** The
  step-level message was fixed in v0.17.0, but the run's own verdict still read
  `warden: step lint failed` — the line the developer actually sees — when the
  truth was that a sibling repo held golangci-lint's machine-global lock. The
  verdict now names the obstacle: `step lint could not run: another process
  holds its lock`. (#90)
- **A missing toolchain is reported as an environment failure, not a build
  failure.** `sh: astro: command not found` from a `js-build`/`js-check` step
  meant the checkout has no `node_modules`, but read as a broken build — and
  blocked pushes whose diff touched no JS at all. Warden now recognizes every
  common shell's wording for a missing executable (plus `Cannot find module`),
  says plainly that nothing is wrong with the change, and names the exact
  install command derived from the lockfile actually present (`npm ci`,
  `pnpm install --frozen-lockfile`, `yarn install --immutable`,
  `bun install --frozen-lockfile`), scoped to the right package in a monorepo.
  It withholds the advice when `node_modules` is already there, since a
  reinstall would not be the fix. The gate still fails — an unbuilt tree is not
  a validated tree. (#91)
- **golangci-lint contention now comes with the permanent cure.** The failure
  message suggests `--allow-parallel-runners` when the lint command doesn't
  already use it. That lock guards a *shared* cache, and warden already gives
  every run its own `GOLANGCI_LINT_CACHE` — so only warden is in a position to
  know the flag is safe here. (#90)
- **`NODE_AUTH_TOKEN` is documented as the supported private-registry path**,
  with an explicit warning against `npm config set`, in the README and in the
  missing-dependency failure message itself. (#91)
- **The pre-commit pass line names the steps that ran.** Under a split policy
  `warden: pre-commit passed.` meant *lint* passed while the suite was unrun, but
  read as "my tree is green" — a commit went through clean while `go test -race`
  was red. Now: `pre-commit passed (lint) — test runs at pre-push.` Closes #78.
- **Hook version-pin skew is visible.** The shim prefers a `warden` on `PATH`, so
  the pin only ever governed developers with no global install — while the shim's
  comment claimed the whole team ran the same verified binary. The pin is a
  bootstrap floor, not a lock; the shim now says
  `hook pins 0.17.0, PATH has 0.18.16 — running 0.18.16`, and `warden status`
  shows each hook's pin and names any divergence. Closes #77.
- **`warden status` surfaces `warden watch`** when a step is deferred to a later
  hook, which is exactly the gap watch exists to close. Closes #79.
- **Desktop notifications are usable.** They were posted via `osascript`, so
  macOS filed them under *Script Editor* — silently suppressed unless that app
  had notification access, and clicking one opened an empty script. Warden now
  prefers `terminal-notifier` (its own identity, click returns to the terminal
  the gate ran in, grouped per repo) and falls back to `osascript`. The content
  is structured too — `warden: pre-push failed` / `repo · branch` /
  `step lint failed` — and `warden status` names a degraded setup, since the
  macOS fallback fails invisibly.
- **A tool that refuses to run concurrently is no longer reported as a lint
  failure.** `golangci-lint` declines to start while another copy holds its lock;
  warden reported that refusal as `step lint failed`, sending developers hunting
  an error that did not exist. It now waits the lock out and, if the budget
  expires, says `could not run (lock contention)`. Closes #81.
- **The `warden-gate` / `warden-verify` actions no longer need a Go toolchain.**
  They ran `go install`, so the documented `setup-go` with
  `go-version-file: go.mod` killed the job *before verifying anything* in any
  repo without a root `go.mod` — a permanently red check that provided zero
  verification while appearing enforced. They now install a released,
  checksum-verified binary, failing closed on a mismatch. Closes #92.

## [0.18.0] – [0.18.16] — 2026-07-11

Seventeen releases in one day, none of which changed how warden behaves. The
series was a single sustained attempt to get npm **trusted publishing (OIDC)**
working, and each failure mode only revealed itself on a real publish — hence a
release per attempt. Recorded as one entry rather than seventeen empty ones,
and noted here because the jump from 0.17.0 to 0.19.0 otherwise looks like
missing history.

### Changed

- **npm packages now publish via OIDC trusted publishing** instead of a
  long-lived token (#63–#75). Getting there needed, in order: publishing with
  `--provenance`; dropping `registry-url` and later restoring it; adding
  `repository.url` to every per-platform package; pinning npm 11.x, because npm
  12 returns `ENEEDAUTH` under trusted publishing; and finally clearing the
  `setup-node` placeholder token, which was overriding OIDC with an empty
  credential and producing a 404.
- Bumped `go.klarlabs.de/mcp` to v1.22.0 (#62) and v1.24.0 (#69).

If you are on 0.17.0, 0.18.16 behaves identically — there is nothing to read
into the gap beyond release plumbing.

## [0.17.0] — 2026-07-07

### Added

- **Floating `v0` action tag.** The reusable `warden-gate` / `warden-verify`
  actions can be referenced as `@v0`, a major-version tag that tracks the latest
  `v0.x` release (a `major-tag` release job keeps it current; it becomes `@v1`
  once warden reaches 1.0.0). Docs recommend `@v0` for convenience and an exact
  version or commit SHA for a security-critical, immutable gate.

### Changed

- **Parallel batches isolate only tree-writers.** Per-step worktree isolation now
  clones an ephemeral worktree only for steps that write the tree (agents);
  read-only checks (`test`/`lint`/scan) share the canonical worktree, which the
  policy contract already guarantees they don't mutate. The common `test‖lint`
  batch materializes no extra dependency copies — the per-batch clone count drops
  from N to the number of writers, usually zero, cutting setup cost most on large
  cross-filesystem JS repos. The v0.10.1 write-race fix is unchanged (ADR-0001
  Phase 4).
- **Docs: guidance on choosing a gate posture and operating the roster.** The CI
  provenance gate doc now covers advisory-vs-required (required suits shared /
  high-assurance / org repos; advisory is usually right for a solo repo), backing
  up your signer against single-key lock-in, and why a bot/CI signing key is best
  avoided (it moves the trust boundary off a human). No code change.

### Fixed

- **A push that advances no branch no longer re-runs the gate.** The pre-push hook
  ignored git's stdin and always gated the current branch's HEAD, so a notes push
  (`refs/notes/warden`), a tag, a branch deletion, or an unrelated ref needlessly
  re-ran the whole validation pipeline and made warden push HEAD. warden now reads
  the pushed-ref list and exits 0 (letting git complete the push) when no
  `refs/heads/*` ref is created or updated. Fail-safe toward gating: it reads
  stdin only when it isn't a terminal (a manual run is never blocked), and an
  empty or unparseable payload still gates. Branch pushes gate exactly as before.
- **The notification test no longer pops a desktop notification.** A unit test
  called the real `notify.Send`, which shells out to `osascript`/`notify-send`, so
  every `go test` run on a machine with a notifier fired a stray "title / body"
  desktop notification. The shell-out is now behind a seam the test stubs.

## [0.16.0] — 2026-07-06

### Added

- **`warden attest` — export provenance as an in-toto attestation** (ADR-0002
  Phase 3). Projects a commit's `refs/notes/warden` record into an in-toto
  `Statement/v1` with a warden predicate type, so provenance can feed sigstore /
  GUAC / policy engines instead of staying a warden-only note. Read-only; pipe it
  to `cosign attest` to sign the statement. Uses a warden predicate (not
  `slsa.dev/provenance`) because warden attests *source*, not *build*, provenance.
- **`warden reattest` — close the squash-merge provenance gap** (ADR-0002
  Phase 3). A squash-merge commit reproduces the gated PR head's tree exactly but
  has no note, so `doctor`/`audit` on the base branch flag it. `warden reattest`
  (run locally by a maintainer whose key is trusted) finds the tree-identical,
  intact, validly-signed source note, carries its evidence onto the squash commit
  marked `reattested_from`, and re-signs locally — **no hosted bot or CI signing
  key**, a materially simpler design than originally sketched. It fails safe:
  with no content-identical validated source it writes nothing, never asserting a
  validation that didn't happen.

### Fixed

- The CI-provenance docs referenced the bundled actions at a `@v1` tag that does
  not exist; they now pin to a real release tag (`@v0.16.0`), matching warden's
  pin-actions-to-a-version convention.

## [0.15.0] — 2026-07-06

### Added

- **Committed trusted-signer roster: `trusted_keys` in `.warden.yaml`**
  (ADR-0002 Phase 3). Instead of hand-passing `--key <fingerprint>` on every
  call, list your trusted signers once — a bare `warden verify` / `verify
  --range` (and so `warden-gate`) then requires a trusted signer automatically.
  Because it rides on config it **inherits through `extends:`**: an org base
  policy names its signers once and every repo unions them in (a repo may add
  its own in a reviewed diff; it can't silently drop the org's). An explicit
  `--key` still overrides. Malformed entries are rejected at config load. New
  `warden key list` shows the effective roster and flags whether this machine is
  in it; `warden key show` now points at the roster.
- **`warden-gate` action — provenance enforcement as a required check**
  (ADR-0002 Phase 2). The enforcement counterpart to the `warden-verify`
  (provenance-skip) reporter: it runs `warden verify --range` on a PR and
  **fails the check** when any commit lacks trustworthy provenance, so un-gated
  commits can't merge. It runs on the PR *head* — whose commits still carry
  their notes — gating the merge *before* GitHub's squash rewrites history (the
  pragmatic answer to the squash-merge break). Inputs: `key` (trusted roster),
  `require-signed`, `skip-merges`, `base`/`head` (auto from the PR/push event),
  `remote`, `warden-version`. Also ships a self-hosted **pre-receive** recipe
  that rejects the push at the remote. See
  [docs/ci-provenance-gate.md](docs/ci-provenance-gate.md).

## [0.14.0] — 2026-07-06

### Added

- **`warden verify --range BASE..HEAD` — a true provenance gate.** Verifies
  *every* commit in a range and exits non-zero if any lacks trustworthy
  provenance, with a per-commit reason (`missing` / `broken-chain` / `unsigned`
  / `untrusted`) and `--json` for CI. Unlike `doctor` — which flags only
  *missing* notes — this fails a **tampered or transplanted** note too, and
  `--require-signed` / `--key <roster>` escalate the bar from "a warden ran" to
  "a *trusted* warden ran and the note is intact." `--skip-merges` (default on)
  omits merge commits, whose parents are gated individually. This is the
  primitive a PR required-check or a pre-receive hook wraps — see
  [ADR-0002](docs/adr/0002-provenance-enforcement.md). Read-only: the push and
  signing paths are untouched.

### Changed

- **A successful push no longer looks like a failure.** On every successful
  pre-push, git prints `error: failed to push some refs` — Warden already pushed
  your gated commit and then fails the hook on purpose to stop git's own
  now-redundant push from racing it (that non-zero exit is what makes git emit
  the error). Warden now pre-empts it with a plain-language line so you know the
  push already succeeded. The underlying behavior is unchanged — it is
  load-bearing for the "only gated commits reach the remote" guarantee — this
  just stops the expected git error from reading as a real one. Documented in
  the README's "How it works".

## [0.13.0] — 2026-07-06

### Changed

- **Desktop pre-push notifications now fire only when useful.** A *passing*
  interactive pre-push notifies only once it has run at least `notify_after`
  (new config, default `10s`) — a fast green gate no longer pops a notification
  on every push (previously it fired after every run, despite the docs saying it
  was for long ones). A *failed/blocked* push always notifies regardless of
  duration, so a stopped push is never missed. `notify: false` still silences
  everything. A malformed or negative `notify_after` (e.g. `10` with no unit) is
  now rejected at config load with a clear error, instead of silently reverting
  to the default and leaving the threshold mysteriously ineffective.
- **A malformed `timeouts` value now fails config load** instead of silently
  meaning "no limit". A typo'd step timeout (`30` with no unit, `5mm`, or a
  negative duration) used to parse to nothing and leave the step with no limit at
  all — so a wedged test or agent could hang the gate unbounded, the exact
  opposite of what the timeout is for. `Validate` now rejects it at load with a
  clear error; `"0"` remains the explicit no-limit marker.

## [0.12.0] — 2026-07-05

### Added

- **Internal: per-step worktree isolation (ADR-0001 Phase 3, part 1).** Steps in a
  parallel batch now each run in their own ephemeral worktree cloned from the
  canonical one, so a step's writes can't race a sibling; the clones are torn down
  after the batch (side-effects discarded). No scheduling change yet — this is the
  foundation for letting finding-producing agents parallelize.

### Changed

- **Coding-agent steps (`review`, `document`, `intent`) run in parallel again —
  safely.** Building on per-step worktree isolation, the scheduler now serializes
  a step only when its **writes must be kept** (a rebase, an auto-fix budget, or a
  step listed under `writes:`). Everything else — including agents — runs
  concurrently, each in its own ephemeral worktree, so they can't race. An agent's
  incidental tree writes are **discarded**; to persist a step's writes, give it an
  auto-fix budget or declare it under `writes:`. This also correctly scopes the
  pre-commit auto-fix capture to those barrier steps. Completes ADR-0001 Phase 3.


- **Internal: one source of truth for "does a step write the tree."**
  `ResolvedPolicy.WritesTree` now backs both the parallel-batch scheduler
  (`Concurrent`) and the kernel's axi effect level, so the two can no longer
  drift — that drift was the root cause of the parallel-step race fixed in
  v0.10.1. No behavior change to runs; see
  `docs/adr/0001-parallel-step-worktree-isolation.md`.

## [0.11.0] — 2026-07-05

### Changed

- **Gitignored dependencies (`node_modules`) are now materialized by default.**
  warden hardlink-copies them into the disposable worktree as real files instead
  of symlinking, so any tool works out of the box — including Next.js /
  Turbopack, which rejects an out-of-root `node_modules` symlink. Hardlinks are
  near-instant on the same filesystem (byte-copy fallback across filesystems).
  Set `symlink_deps: true` to force the old fast symlink (fine for
  tsc/eslint/vitest, cheaper for a large `node_modules` on a separate `/tmp`
  filesystem). The per-step `materialize_deps:` key is deprecated (materialization
  is now the default) but still parsed for compatibility.

## [0.10.1] — 2026-07-05

### Fixed

- **Linked worktrees with a symlinked `node_modules` now work.** When the live
  checkout is itself a git worktree (e.g. `.claude/worktrees/…`), `node_modules`
  is commonly a symlink back to the main checkout's copy. warden's dependency
  exposure only handled a real directory and silently skipped the symlink, so the
  disposable worktree got no `node_modules` and every JS step (typecheck / lint /
  test / build) failed. It now resolves a symlinked dependency dir to its real
  target and exposes the actual deps (or hardlink-copies them under
  `materialize_deps`).

### Security

- **Parallel steps no longer share a worktree with a writer.** Coding-agent
  steps (`review`, `document`, `intent`, or any step a rule assigns an agent to)
  edit files, but were scheduled to run concurrently with `test`/`lint` in the
  same directory — a data race that could corrupt what the checks read. They now
  run as sequential barriers. New `writes: [step…]` config marks a custom step
  (codegen, formatter) as a tree-writer so it also runs alone. See
  `docs/adr/0001-parallel-step-worktree-isolation.md`.

### Changed

- The default **pre-push step order** is now `intent, rebase, review, document,
  test, lint` (was `…review, test, document, lint`), grouping the writing agents
  ahead of the read-only checks so `test`‖`lint` still share one parallel batch.
  Repos with an explicit `steps:` list are unaffected.

## [0.10.0] — 2026-07-05

A security-hardening release closing every finding from a deep multi-agent
review, plus the Next.js/Turbopack worktree fix. Several changes tighten
behavior (fail-closed) — see **Changed** before upgrading.

### Security

- **Provenance is now bound to the commit it attests.** The signed `RunRecord`
  gained a `CommitSHA` (covered by the signature), and `warden verify` requires
  `record.CommitSHA == <commit>`. Previously a validly-signed note could be
  transplanted onto — or replayed against — any other commit and still pass
  `verify --key <trusted>`, letting CI provenance-skip skip checks on
  attacker-controlled code.
- **`warden verify` fails closed.** It no longer treats an empty `{}` (or any
  no-evidence) note as validated, and `audit`/`doctor` only call a note "intact"
  when it actually attests its commit.
- **The self-fetched warden binary is verified before it runs.** The generated
  git hook, `install.sh`, and `install.ps1` now check the downloaded archive's
  SHA-256 against `checksums.txt` (from the pinned release tag) **before**
  `chmod +x`/extraction, re-verify the `~/.warden/bin/<ver>` cache on every run
  (dir created `0700`), and fail closed on mismatch. Releases now publish a
  **cosign-signed** `checksums.txt`. (Residual: the fetch verifies the checksum
  but not yet the cosign signature over the same channel — see `SECURITY.md`.)
- **`extends:` is contained to the repo.** A `.warden.yaml` can no longer inherit
  its `commands:`/rules from an absolute or `../`-escaping path outside the
  repository (which also read arbitrary files).
- **MCP `run_trigger` refuses by default.** The MCP/`axi` surface auto-approves,
  so running a possibly-untrusted repo's `.warden.yaml` commands now requires an
  explicit opt-in (`WARDEN_MCP_ALLOW_RUN=1`, or `--trust` for `axi run-trigger`).
  Read-only tools (`policy_explain`, `steps_list`) are unaffected.
- **Custom step names are validated** (`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`), closing a
  path-traversal where a name like `x/evil` resolved `warden-step-x/evil` to a
  repo-relative executable.
- **Auto-fixes are only written back when a step was authorized to fix.** A
  passing pre-commit no longer re-applies arbitrary tree mutations made by
  read-only steps to your working tree — capture happens only when a step holds
  an `auto_fix` budget.
- **Runs are cancellable and crash-safe.** Ctrl-C/SIGTERM now cancels a run
  (and can no longer auto-approve a push after you abort); a panic in a parallel
  step becomes a step error instead of crashing the gate and leaking the
  worktree; timed-out steps are killed by process group so children don't orphan.
- **Glob matching is linear-time**, closing a ReDoS where a crafted
  `paths:`/`cache:` pattern against a long path could hang the gate on push.

### Added

- **`materialize_deps:` — real (not symlinked) dependency dirs for build steps.**
  warden symlinks gitignored `node_modules` into the disposable worktree (fast,
  fine for `tsc`/`eslint`/`vitest`/Node), but Next.js 16 / Turbopack rejects a
  `node_modules` symlink resolving outside the worktree root
  (`TurbopackInternalError: Symlink node_modules is invalid…`). List the affected
  steps under `materialize_deps` (e.g. `[build]`) and warden hardlink-copies the
  deps as real files for runs that include one of them; other runs keep the fast
  symlink. Hardlinks fall back to a byte copy across filesystems; internal `.bin`
  symlinks are preserved.

### Changed

- **Legacy provenance notes (written before this release) fail `verify`** — they
  carry no `CommitSHA` binding, so they must be re-validated. Correct fail-closed
  behavior, but re-run warden on affected commits.
- Inherited (`extends`) step lists now **merge** (union) rather than being
  replaced, so a base can't silently have a required step dropped; partial
  `risk:` overrides now merge field-by-field.

## [0.9.0] — 2026-07-04

### Added

- **`warden init` generates comprehensive, multi-ecosystem configs.** Instead of
  detecting a single top-level language, init now walks the repo for every
  buildable unit (skipping `node_modules`/`vendor`/build dirs) and composes a
  path-scoped lint + test step per ecosystem — so a Go module at `apps/api` and
  a TypeScript app at `web` both get gated (`cd apps/api && …`, `cd web && …`),
  with `pre_commit` running the lints and `pre_push` the tests + lints. A nox
  `security-scan` step is added when nox is on PATH. Single-language repos are
  unchanged (unprefixed `lint`/`test`). Language knowledge stays in
  `LanguageCommands` (Go, Rust, JS, TS, Python), so a new language is a table
  entry, not new code. (#13)

## [0.8.4] — 2026-07-04

### Fixed

- **Per-run golangci-lint cache (no more stale-cache phantom failures).**
  golangci-lint caches results keyed to absolute paths; because each gate run
  uses a fresh random worktree, a shared cache returned results referencing a
  deleted worktree path — so `//nolint` directives weren't honored and it
  reported failures on clean code (cleared only by `golangci-lint cache clean`).
  Steps now get a per-worktree `GOLANGCI_LINT_CACHE`, cleaned with the worktree.
  (#11)
- **The gate fails fast when the warden binary can't run.** If the resolved
  binary can't start (Gatekeeper-quarantined, corrupt, blocked), the hook shim
  used to hang on `exec`, wedging every commit/push. The shim now preflights a
  time-boxed `--version` and, on a hung/unrunnable binary, exits with an
  actionable message instead of hanging. (#12)

## [0.8.3] — 2026-07-03

### Fixed

- **A failing step in a parallel batch now reports cleanly.** When one step in a
  concurrent batch failed, the run went terminal and the record loop still tried
  to fold the remaining outcomes in, surfacing the opaque `record step X: run is
  already terminal` instead of a `step Y failed` naming the real culprit. The
  loop now stops at the terminal transition, so a parallel gate failure is
  legible.

## [0.8.2] — 2026-07-03

### Fixed

- **Steps no longer inherit the git hook environment.** git exports
  `GIT_INDEX_FILE`, `GIT_DIR`, etc. when running a pre-commit/pre-push hook.
  Steps inherited them, so a git-aware tool inside the disposable worktree —
  notably `golangci-lint --new-from-rev` — resolved git against the live hook
  index instead of the worktree and mis-reported (e.g. flagging the whole
  backlog instead of just the change). `stepEnv` now scrubs those vars, the same
  way warden's own git subcommands already did. This makes incremental linting
  (`new-from-rev`) reliable in the gate, so a strict linter can be adopted on a
  repo with existing debt without a big-bang refactor.

## [0.8.1] — 2026-07-03

### Fixed

- **Homebrew install no longer hangs on first run.** The cask binary isn't
  notarized, so macOS Gatekeeper quarantined it and the first `warden`
  invocation blocked on an unsigned-binary check (`spctl: rejected`). The cask
  now strips the quarantine attribute on install (`xattr -dr
  com.apple.quarantine`), so the CLI runs immediately after `brew install`.

## [0.8.0] — 2026-07-03

### Added

- **`node_modules` passthrough for JS/TS steps.** The validation worktree is a
  git worktree, so it only contained tracked files — gitignored `node_modules`
  was absent and steps like `tsc`, `eslint`, or `vitest` failed with "command
  not found". Warden now symlinks each `node_modules` from the live checkout
  into the worktree (root and nested — `web/`, `apps/*/`, `site/`), so JS/TS
  gates resolve their dependencies with no reinstall. This makes warden work
  out of the box for Node and Go+JS monorepos; commands no longer need an
  `npm ci &&` prefix.

## [0.7.1] — 2026-07-03

### Fixed

- **Staged binary files no longer fail the pre-commit gate.** Worktree seeding
  captured and applied the staged diff without `--binary`, so committing an
  image or other binary asset failed with "cannot apply binary patch … without
  full index line". The staged-diff and auto-fix diffs now round-trip binaries
  (`git diff --binary` / `git apply --binary`).

## [0.7.0] — 2026-07-02

### Added

- **Parallel steps** — independent read-only checks run concurrently; the gate
  is as slow as the slowest check, not the sum. `parallel: false` opts out.
- **Step-level cache** — `cache:` globs skip a step when its declared inputs are
  byte-identical to its last passing run.
- **Per-step timeouts** — `timeouts:` kills and fails a wedged step.
- **Signed provenance** — per-machine ed25519-signed notes; `warden key show`
  and `warden verify --key` add a trust gate. `warden-verify` action `key:` input.
- **SBOM in the note** — signed digest of every dependency lockfile at validation.
- **`warden why <commit>`** — explain what the gate did for a commit from its note.
- **Streamed step output** in the TUI, plus **collapsible findings** (`f`) and
  **jump-to-file** (`1-9` → `$EDITOR`).
- **Desktop notification** when an interactive pre-push finishes.
- **`warden attach`** — watch a running gate live from another terminal.
- **`warden watch`** — re-run the fast checks on save.
- **PR comment** — sticky gate-result comment on a passing push.
- **`warden recipes`** — paste-able check recipes (gitleaks, semgrep, trivy, …).
- **`extends:`** — inherit a base config across repos (org policy sync).

## [0.6.0] — 2026-07-01

- Initial public release: native `pre-commit`/`pre-push` hooks, worktree
  isolation, rule-based policy, hash-chained provenance + CI provenance-skip,
  config-driven custom steps and agents, interactive TUI, `warden import`,
  and multi-channel install (go / npx / brew / curl).

[0.7.1]: https://github.com/klarlabs-studio/warden/releases/tag/v0.7.1
[0.7.0]: https://github.com/klarlabs-studio/warden/releases/tag/v0.7.0
[0.6.0]: https://github.com/klarlabs-studio/warden/releases/tag/v0.6.0
