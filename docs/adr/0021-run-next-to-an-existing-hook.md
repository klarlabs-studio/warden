# ADR 0021 — Run next to a hook that is already there

- Status: **Accepted** (2026-12-26, by the owner)
- Date: 2026-12-25
- Issue: #559. Decides D3 in [the strategy](../strategy.md).

## Context

`warden init` refuses when a hook it does not own is in the way. That is safe,
and it means that a repository with Git LFS, which installs a `pre-push` hook,
cannot use warden's push gate at all.

Three facts shape the answer:

- An existing pre-push hook may **send** something. Git LFS uploads files.
- An existing pre-commit hook may **change** what is committed.
- Warden sometimes pushes itself, with `--no-verify`. Git then runs no hook, so
  a hook called only from the shell script would miss exactly that push.

## Decision

1. **Opt-in.** `--keep-existing` on `init` and `hooks enable`. Without it,
   refusing stays the behaviour.
2. **Rename, never copy or edit.** The old hook becomes `<hook>.before-warden`.
   Disabling renames it back. The file's presence is the arrangement: every
   hook warden writes while it is there runs it, so a re-pin cannot lose it.
3. **Warden runs it, not the shell script,** so it can run between the gate and
   either kind of push. The script passes `--existing-hook`. A warden that does
   not know the flag stops.
4. **Order.** pre-commit: the existing hook, then warden. pre-push: warden, then
   the existing hook, then the push.
5. **Either failure stops the commit or push,** and nothing then says that a push
   happened.
6. **Outside the gate.** The note does not mention it, and it is not a step.
7. **Only the user can change what runs.** The file is owned by the user, not
   writable by others, and no symbolic link; checked when it is kept and before
   every run.
8. **Not for Lefthook.** `lefthook run` installs its own hooks again when its
   configuration has changed. That would remove warden's hook in silence, so
   `--keep-existing` refuses a hook that runs Lefthook and names `warden import`
   (#558), which runs it as a step.
9. **Interrupts.** No time limit. Without a terminal the hook leads its own
   process group, and warden ends all of it. On a terminal it stays in the
   foreground group, where the terminal sends Ctrl-C to everything in it: in a
   group of its own, a prompt for a password would wait for ever.

## Consequences

- A repository with Git LFS can use both gates.
- When warden pushes itself and the existing hook fails, no note was written yet,
  so the next push runs the gate again. When Git pushes, the note is published
  and the next push can reuse the gate (ADR 0016).
- **Limit:** on a terminal, a signal sent to warden alone (`kill`, not Ctrl-C)
  ends the hook, but not what the hook started.
- **Limit:** only the file is checked, not the folder it is in. Who can write to
  the hooks folder can replace the kept hook, also between the check and the
  run. They can replace warden's own hook in the same way, and with it the gate.
- **Limit:** an older warden's `hooks repin` writes a hook without the kept one.
  `warden status` reports it.

## Alternatives considered

- **The shell script runs the existing hook after warden.** Misses warden's own
  push, and then the remote refuses the push or lacks the files.
- **The existing hook first at pre-push.** Files would be uploaded before the
  credentials check.
- **Run it as a gate step.** Steps run in a separate worktree without Git's
  arguments and refs, and the note would claim a check warden cannot judge.
