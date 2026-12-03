# Polecat Lifecycle

Polecats have three lifecycle layers that operate independently: the identity,
the sandbox and the session. The design rule: **clean completion retires the
live polecat session**; the agent identity and the landing evidence persist.

## Operating states

| State | Meaning |
|-------|---------|
| **Idle** | No hook, no session, no unlanded work or cleanup state: available capacity |
| **Working** | Session alive, hook set, doing assigned work (after `gt sling`) |
| **Submitted** | `gt done` pushed the branch and exited; the bead carries `gt:ready-to-land` and awaits the landing worker. Not a stall, and not reusable until the bead lands |
| **Done** | The work landed and the session is retired. The next `gt sling` reuses the polecat only once the workstate gate finds it clean (`internal/polecat/workstate.go`) |
| **Stalled** | A hook but no live session: the session crashed, was interrupted or timed out. The daemon restarts it |
| **Zombie** | A live session whose worktree directory is gone (an incomplete nuke); `gt polecat list` reports a polecat-named session with an agent bead but no sandbox. A session with no agent bead is foreign, not a zombie |

Happy path: IDLE -> WORKING (`gt sling`) -> SUBMITTED (`gt done`) -> DONE (the
bead lands).

## Completion

When a polecat runs `gt done`, it:

1. rebases onto the target, runs the local gate, pushes the branch and labels
   the work bead `gt:ready-to-land`;
2. clears its hook and sets the agent state to "done";
3. kills its own session (PID-excluding cleanup);
4. leaves the branch and the READY TO LAND block on the bead for the landing
   worker.

The daemon's landing worker owns landing ([ADR 0004](../adr/0004-daemon-lands-work.md)):
it merges onto the target in a throwaway worktree, gates and reviews the merged
tree, pushes, reads it back, and writes the landing record to the bead. A
rejection is written to the bead and the bead is re-dispatched to a fresh
polecat at most twice, then parked (`land.MaxReworkAttempts` is 3).

## The three layers

| Layer | Component | Lifecycle |
|-------|-----------|-----------|
| **Identity** | Name from the pool, agent bead, landing records | Permanent; the name is kept until an explicit `gt polecat nuke` |
| **Sandbox** | Git worktree and branch (`polecat/<name>/<issue>+<suffix>`) | One per assignment; retired by cleanup after durable handoff |
| **Session** | Claude context window | Ephemeral; cycles when the context fills |

**Session.** Cycling is normal operation, not failure: `gt handoff --cycle` at a
full context, a compaction, or a crash that the daemon restarts. The polecat is
the same one and the sandbox stays; the new session reads its hook with
`gt prime`. Git commits, staged changes and the hook survive a session end.
Only `gt done` signals completion.

**Sandbox.** The worktree exists while the polecat is active or awaiting
cleanup, and survives session cycles. `gt done` leaves the branch in place for
the landing worker. `gt sling` prepares a fresh branch for each new assignment.
Cleanup owns sandbox retirement; `gt polecat nuke <rig>/<polecat>` is the manual
destructive path.

## Anti-patterns

- **Manual state transitions.** Do not drive a polecat's state from outside
  (`gt polecat done`, `gt polecat reset`). The polecat runs `gt done` from its
  own session; only `gt polecat nuke` removes one.
- **Treating a session restart as lost work.** Commits, staged changes and the
  hook persist; `gt prime` resumes where the old session stopped.
- **Leaving a stalled polecat.** A hook with no session is a failure. The
  daemon's `patrol_scan` tick restarts it in the existing sandbox; if it is
  unrecoverable, `gt polecat nuke` it and `gt sling` the bead again.

## Supervision

The daemon is the only process that kills or restarts a polecat
([ADR 0003](../adr/0003-one-supervisor-no-idle-llm.md)). Its `patrol_scan` tick
([ADR 0005](../adr/0005-patrol-scan-tick.md)) restarts a polecat whose session
is dead on two consecutive samples while it holds work, unless the town is
already at its polecat cap (the agent's `polecat_pool.seats.<agent>.cap`, or
`max_total` across every seat), in which case the seat stays hooked until one
frees. It closes the molecules of hooked work whose polecat is gone and returns
that work bead to the ready queue with its surviving branch recorded. It does
not force session cycles, interrupt a live session, re-sling or reset work. A
polecat that needs help runs `gt escalate`.

## Key files

- `internal/done/`: work submission and done-state handoff; `internal/cmd/done.go` is the cobra shell around it
- `internal/cmd/done_agent_state.go`: the hooked-bead close and agent-bead state write
- `internal/cmd/sling.go`, `internal/cmd/polecat_spawn.go`: capacity allocation, branch setup
- `internal/cmd/handoff.go`: session cycling
- `internal/patrolscan/`: dead-session restart, orphaned molecules, dead-holder recovery
- `internal/landworker/`, `internal/land/`: the landing worker
- `internal/polecat/manager.go`: stale detection, done-state projection, pool management

## Related

[Overview](../overview.md), [Molecules](molecules.md), [Propulsion Principle](propulsion-principle.md).
