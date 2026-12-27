# ADR 0024 — A queue that cannot be used stops the push

- Status: **Accepted (owner, 2026-12-27)**
- Date: 2026-12-27
- Issue: #577

## Context

A user can name a program in their own `config.yaml` that every pre-push gate
waits for (`pre_push_prefix`). People set it up so that gates do not all start at
once.

When warden could not use that file, it said so in one line and ran the gate
without the queue. A typing mistake therefore switched the queue off, and every
push on that machine started its gate at once. Since #572 a queue that ends
without letting the gate run stops the push, so the two cases did not fit
together.

## Decision

1. **If the file cannot be used and may name a queue, no gate runs.** The push
   stops with exit code `78`, the reason and how to repair the file.
2. **"May name a queue" is a yes when in doubt.** Only a file that warden can
   read, and that says nothing like `pre_push_prefix`, is a no. For this question
   alone warden reads a file it refused, and only a regular one of at most
   64 KiB in plain UTF-8. A misspelled `pre_push_prefix` is a yes too; a prefix of
   something else, such as `log_prefix`, is not.
3. **A file that names no queue has none to lose.** The gate runs, with a notice.
4. **An unknown key does not take the queue away.** Warden ignores it and says so:
   a newer warden may know it.
5. **A queue program that is not installed stays a notice,** and the gate runs.

## Consequences

- A push that until now ran its gate without the queue can stop after an upgrade.
  The owner accepted this by name for two setups that worked:
  - `config.yaml` is a symlink, as dotfile managers make it;
  - the file or its folder is writable by group or others.
- Nothing is published by a push that stops there, and `git push --no-verify`
  still starts no hook.

## Alternatives considered

- **Leave it at a notice.** One line in the output of a push is easy to miss, and
  the machine is overloaded by then.
- **Stop for every file that cannot be used.** Somebody who only set `history:`
  has no queue, and would lose their push over it.
- **Exit code `75`.** It means "try again", and trying again does not repair a
  file.
