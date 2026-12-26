# ADR 0022 — A local history of gate runs

- Status: **Accepted** (2026-12-26). The owner decided D5 in
  [the strategy](../strategy.md) with it: on by default.
- Date: 2026-12-26
- Issue: #562

## Context

Warden measures every step of every run, prints the times and forgets them. A
note keeps the times of a passed push only. So nobody can say where the time
goes, how often the same content is checked again, or which step fails most.

## Decision

1. **One line per gate run** in `<git dir>/warden/history.jsonl`, shared by the
   linked worktrees of a clone. `warden report` reads it.
2. **Times, results and step names, nothing else.** No output, finding, file
   name, branch, remote, command or person. The content is named by its tree
   hash, to recognize a repeated run. A step name is cut at 64 characters.
3. **It stays here.** It is not in the note, not in a status, and not pushed.
   The file is readable by its owner only.
4. **It is evidence of nothing.** A step can write to the file. Nothing in
   warden decides by it, and the report says "local, not signed".
5. **It never holds up a run.** The line is written when the result is final and
   the note published. The lock is tried once; without it the line is added and
   the file is not shortened. A finished run waits at most 250 ms, and an
   interrupt ends that wait at once. A line that cannot be written is one notice
   and changes no result.
6. **It is bounded.** At 1 MiB the file is cut to its newest 768 KiB, about
   1,500 runs. If another process holds the lock for ever, warden stops adding
   lines at 4 MiB.
7. **On by default, and the user's choice.** A history nobody switched on is
   empty when it is needed. `history: false` in the user's own `config.yaml`
   switches it off; it is never a repository's setting. `warden clean` removes
   the file. A `config.yaml` that cannot be read switches it off too, because it
   may say so.

## Consequences

- Who started a run (a person, an agent or CI) is not recorded. Warden could only
  guess it. A later schema can add it.
- A run killed with SIGKILL leaves no line. A line added without the lock, while
  another process shortens the file, can be lost.
- Runs that overlap add up as work, not as time on the clock.
- The report covers one clone.
- A warden that does not know `history:` refuses the whole `config.yaml`, and
  runs the gate without a `pre_push_prefix:` that is in it. Update every warden
  of the machine before switching the history off.

## Alternatives considered

- **Reading the times from the notes.** They hold passed pushes only, and are
  public.
- **Off until asked for.** Then it is missing on the day somebody asks where the
  time went.
- **Always on, without a switch.** A file about a user's work needs one.
- **A database.** One more dependency for a file of 1 MiB.
