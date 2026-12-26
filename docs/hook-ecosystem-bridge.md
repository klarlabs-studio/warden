# Reuse existing hook definitions

`warden import` previews a configuration built from existing automation.
`warden import --write` saves it to `.warden.yaml`; review the preview first,
especially when replacing an existing Warden configuration.

## Next to an existing hook

Warden installs a `pre-commit` and a `pre-push` hook. When a hook with that name
is already in `.git/hooks`, it refuses, unless you ask it to keep that hook:

```sh
warden init --keep-existing
warden hooks enable pre-push --keep-existing   # one hook only
```

The old file is renamed to `<hook>.before-warden`, with its contents and mode
unchanged, and warden runs it outside the gate:

| hook | order | why |
|---|---|---|
| pre-commit | the existing hook, then warden | it may format and stage files; warden must check what is really committed |
| pre-push | warden, then the existing hook, then the push | it may upload, as Git LFS does; nothing leaves before the gate has passed |

- **A failure of either stops the commit or push.** When the existing pre-push
  hook fails, the gate has already passed. Pushing again soon can reuse it.
- **It gets what Git gives it:** the arguments, the list of refs and the
  environment, without variables that begin with `WARDEN_`. A push that moves no
  branch (tags) runs it without a gate, as before.
- **When warden pushes itself** (a rewritten branch, or a pull request to open)
  Git runs no hook. Warden runs the existing one before that push, with the
  commit it really sends.
- **There is no time limit.** Ctrl-C ends the hook and what it started.
- **The file must be yours alone:** owned by you, not writable by group or
  others, executable, and not a symbolic link. Warden checks this when it keeps
  the file and before each run, and stops otherwise.
- **Not for Lefthook.** It installs its own hooks again when its configuration
  has changed, and warden's would be gone. `--keep-existing` refuses it; see
  [pre-commit, prek and Lefthook](#pre-commit-prek-and-lefthook).
- **The note says nothing about it.** It ran outside the gate, and warden does
  not vouch for it.

`warden status` shows the arrangement. `warden hooks disable <hook>` puts the old
file back. Only `pre-commit` and `pre-push` are touched; the other hooks of Git
LFS stay as they are.

**With several warden versions on one machine:** a warden from before this
feature stops at a hook that has a kept file, so nothing is left out silently.
But its `warden hooks repin` and `enable` write a hook without the kept one.
`warden status` then says that the existing hook is not run, and `warden hooks
enable <hook>` with the new version repairs it.

A `core.hooksPath` that points elsewhere is still refused; see below for Husky.

## Husky pre-commit

A regular `.husky/pre-commit` file becomes a dedicated `husky-pre-commit`
command, alongside any lint or test commands detected from other sources:

The generated command captures the staged tree, runs the script with
`HUSKY=1 PATH="node_modules/.bin:$PATH" sh -e .husky/pre-commit`, then checks
that tracked files and the index still match that snapshot. The generated
configuration schedules this command under `steps.pre_commit` and includes
`writes: [husky-pre-commit]` for conservative scheduling.

The hook runs in Warden's disposable staged worktree. Both file contents and
the worktree's index represent the staged snapshot. Unstaged edits in the
developer's checkout are excluded. The writer declaration serializes the hook
with other checks because a formatter or staged-file tool may edit files.
The bridge rejects hooks that change tracked files or the index, even when
the script exits successfully. Such changes stay in the disposable worktree.
Run formatters in your checkout and stage their output before retrying. This
prevents a successful check on rewritten files from approving the original
staged content. Review hooks that invoke Git operations before adoption.

The command keeps the original script and uses `sh -e`, with repository-local
Node binaries on PATH. A missing script or an unavailable command fails the
step. `HUSKY=0` disables Husky's own launcher but does not disable this explicit
Warden command. Personal Husky startup files are not loaded. Configure required
runtime initialization in the command.
This generated bridge requires host execution: it reads the disposable Git
index, and the current container adapter does not expose host Git metadata.
Container commands can run standalone checks, but a Git-index bridge for
containerized Husky hooks is separate work.

Track the hook and required helper files. Older hooks that source
`.husky/_/husky.sh` need that helper inside the disposable worktree; import
reports this dependency, and a missing helper fails execution. Prefer a
standalone hook when migrating. Symlinked hook files or directories are not
automatically imported. This importer recognizes the root `.husky` directory;
custom or nested hook directories require an explicit command.

### Activate the Git gate

Import generates configuration; it does not change Git's hook location.
Husky commonly sets `core.hooksPath` to `.husky/_` or `.husky`, while Warden
installs its shims in `.git/hooks`. Check the effective value and its origin:

```sh
git config --show-origin --get core.hooksPath
```

Warden checks Git's effective hook directory before `init` or hook enablement.
If another directory is selected, it refuses before installing shims or
recording an adoption point. `warden status` reports the hooks as inactive,
even if managed shims remain in the default directory. It does not change
hook ownership automatically.

Before `warden init`, deliberately select Warden's hook directory when ready to
switch gate ownership. For a normal checkout this can be set locally with
`git config --local core.hooksPath .git/hooks`. Linked worktrees share the
common Git directory's hooks; Warden installs there rather than beside a
worktree's private index and HEAD. Use an appropriate shared path if explicitly
selecting a directory for linked worktrees. Re-running Husky's installation or a
package `prepare` script may change this setting again; check it after installs.

This switch affects every Git hook. Only pre-commit is bridged automatically.
Import reports other recognized Husky hooks without translating them: pre-push
needs remote arguments and ref data on stdin, and commit-msg needs the message
file argument. Preserve their behavior deliberately before changing hook
ownership. Calling those scripts without their Git context could pass without
checking the intended input.

## Python pre-commit

## pre-commit, prek and Lefthook

`warden import` does not translate the hooks of these tools. The tool runs its
own configuration, as one step per Git hook:

| Configuration | Steps | Runs |
|---|---|---|
| `.pre-commit-config.yaml`, `.yml` | `pre-commit-hooks`, `pre-push-hooks` | `prek` if it is installed, otherwise `pre-commit` |
| `prek.toml`, `[tool.prek]` in `pyproject.toml`, `[package.metadata.prek]` or `[workspace.metadata.prek]` in `Cargo.toml`, and a YAML file with `repo: builtin` | `prek-pre-commit`, `prek-pre-push` | `prek` |
| `lefthook.yml` and the other names and formats Lefthook reads | `lefthook-pre-commit`, `lefthook-pre-push` | `lefthook` 2 |

These steps stand next to `lint` and `test`. A Makefile target or a package
script does not hide them. The hooks of pre-commit run again in the push gate,
so a commit made with `--no-verify` is checked there.

**What is different in the gate**

- The hooks run on **all files**, not only the staged ones. A repository with old
  findings fails at first.
- The step fails when **every hook was skipped**, and names each one with the
  tool's reason. `SKIP`, `LEFTHOOK=0` and similar variables do not switch it off.
- The step fails when a hook **changed a file**. Run the tool in your checkout
  and stage the result.
- Lefthook runs with `--no-auto-install`, because it would replace warden's
  hooks with its own, and with `--skip-lfs`, because the gate must not upload.

**Lefthook 2.0 or later is needed.** warden is tested with 2.0, 2.2 and 2.3.
Versions up to 1.8 do not know `--skip-lfs`. The step then fails with `unknown
flag: --skip-lfs`, before any hook has run: update Lefthook.

**What the note proves about the hooks.** The note names the commit. The commit
holds the tool's configuration, with the version of each hook, and `.warden.yaml`
with the command that ran. So a reader can prove which hooks were configured. The
note does **not** say which of them ran or were skipped, for example because no
file matched. warden could take that only from the text the tool prints, and a
hook can print a line that looks the same.

A gate that passes repeats that text for you, and only for you:

```
warden: pre-commit-hooks: the tool reports 2 hooks run (check words, noisy one) and 1 skipped (go formatting)
```

This works for the steps `warden import` writes, with prek, pre-commit and
Lefthook 2.3. For other output there is no such line.

**What warden cannot see:** a hook that runs and checks nothing. The usual case
is a hook that looks at staged files by itself, such as `gitleaks` or
`trufflehog` from their own repositories, or a command with `--staged`. It works
at pre-commit. At pre-push nothing is staged, and it passes. `import` names such
hooks and does not use them as `security-scan`.

**What is not taken over.** `import` says so for each case. A Lefthook hook is
left out whole when a part of it would be missing or act differently:

- `remotes`: Lefthook leaves these hooks out without an error when they were not
  downloaded.
- `only` or `skip` with a branch or a command: the gate runs on no branch.
- `use_stdin` or an argument such as `{1}` at pre-push: a step gets neither.
- `extends` with a file that is missing or outside the repository.
- More than one main file, or a file that cannot be read.
- Hooks other than pre-commit and pre-push, such as `commit-msg`.

**lint and test.** `import` writes them only when something names their command:
a Makefile target, a package script, a CI workflow, or a local test hook. It
prints the line to add otherwise. The profiles `standard` and `strict` need both.

If the tool has already installed its own hooks in `.git/hooks`, remove them
first (`lefthook uninstall`, `prek uninstall` or `pre-commit uninstall`);
`warden init` does not overwrite them, and with `--keep-existing` the hooks of
pre-commit and prek would run twice. If Lefthook also ran Git LFS for you, run
`git lfs install` after `lefthook uninstall`, and then keep that hook with
`--keep-existing`.

No bridge infers which checks are deterministic. They are not opted into
predictive caching automatically. Execution success records the outcome of the
configured command; it does not establish that every possible hook ran.

See [container execution](container-execution.md) and
[predictive staged validation](predictive-cache.md) for their separate setup.
