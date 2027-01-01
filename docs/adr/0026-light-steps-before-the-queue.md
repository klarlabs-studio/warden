# ADR 0026 — Light steps run before the gate queue

- Status: **Proposed**
- Date: 2027-01-01
- Issue: #545

## Problem

With `pre_push_prefix` (#542) the whole gate waits for its turn. Checks that
take seconds answer after the queue does, and a push that fails one of them has
waited for nothing.

## Decision

The repository names the steps that need no slot:

```yaml
steps:
  pre_push: [credentials, rebase, lint, security-scan, test]
light_steps: [credentials, rebase, lint, security-scan]
```

None by default. The user's queue stays the user's setting; without one, the
order does not change. With one, the light steps run first, in the declared
order, and the queue is entered for the rest only when they pass. If every step
is light, the queue is not entered.

**A step goes first only if running it early judges what running it in its
place would.** A step that can change files (`auto_fix`, `writes:`, an agent
step) never does; nothing does after a waiting step that changes files.
`rebase` is warden's own and quick: it may go first when it is listed light,
but never ahead of a step listed before it. warden has no other notion of one
step depending on another. A step named light that has to wait runs with the
rest, and the run says why.

**After the wait** the run goes on only if the push is still wanted, the branch
is at the same commit, the gate's worktree is as the light steps left it and the
configuration reads the same. Otherwise nothing more runs and no note is
written. The runner setting is asked before the first step and after the checks.

**One gate.** One evidence chain and one signed note, with the steps in the
policy's order. Step and batch times are each half's own; `duration_ms` leaves
the wait out. A cancelled, ended or unusable queue means no note, whatever the
light steps said.

**A light step that stops being light** is named: above two minutes the run
says so and asks to take it out of `light_steps`.

## Unchanged

- A step's `timeouts:` starts when the step does, so the wait costs no budget.
- The disposable worktree and the build cache are held through the wait, as
  before. The sweep of left-over worktrees goes by the owning process, which is
  alive.
- A retry of a push whose gate passed reuses the pass: no step, no wait
  (ADR 0016). A gate that ended during the wait left nothing to resume; the next
  push runs the light steps again.

## Consequences

- A repository now decides that some of its commands start without the user's
  queue. It already decides what those commands are.
- The light steps add their load while the queue is full.
- A rebase that went first is as old as the wait when the push happens.
- With a queue setting that cannot be used (ADR 0024), the light steps run
  before the gate stops.
- A warden older than this refuses `light_steps`.

## Open, for the owner

| Question | Recommendation |
|---|---|
| May a user refuse light steps on their machine? | Not yet. Add a user setting when somebody needs it. |
| Is two minutes the right limit, and should it be a setting? | Keep it fixed until a repository has a reason. |
