# Gas Town Glossary

Gas Town is an agentic development environment that runs many coding agents at once through the `gt` and `bd` (Beads) binaries, in git-managed directories.

## Core Principles

### MEOW (Molecular Expression of Work)
Breaking large goals into detailed instructions for agents. Supported by Beads, Epics, Formulas, and Molecules. MEOW ensures work is decomposed into trackable, atomic units that agents can execute autonomously.

### GUPP (Gas Town Universal Propulsion Principle)
"If there is work on your Hook, YOU MUST RUN IT." This principle ensures agents autonomously proceed with available work without waiting for external input. GUPP is the heartbeat of autonomous operation.

### NDI (Nondeterministic Idempotence)
The overarching goal ensuring useful outcomes through orchestration of potentially unreliable processes. Persistent Beads and the daemon's supervision guarantee eventual workflow completion even when individual operations may fail or produce varying results.

## Environments

### Town
The management headquarters (e.g., `~/gt/`). The Town coordinates all workers across multiple Rigs; the operator works from it, and town-level state (config, agent identity, cross-rig coordination) lives in its `mayor/` directory (a path name kept from the retired mayor role; no mayor process runs).

### Rig
A project-specific Git repository under Gas Town management. Each Rig has its own Polecats and Crew members. Rigs are where actual development work happens.

## Town-Level Roles

### Daemon
The Go background process, not an agent. It is the only process that kills or restarts a session, runs the `patrol_scan` tick that restarts a dead polecat holding work, and hosts the landing worker.

### Landing worker
The daemon's per-rig loop that lands work. It picks up beads labelled `gt:ready-to-land` by `gt done`, merges the branch onto main in a throwaway worktree, runs the gate and review on the merged tree, pushes, and writes the landing record to the work bead. It is the only non-human route to main.

## Rig-Level Roles

### Polecat
Worker agents with persistent identity but ephemeral sessions. Each polecat has a permanent name and agent bead; its work history is the beads it closed and their landing records. Sessions and sandboxes are ephemeral, spawned for a task and cleaned up on completion, but the identity persists. They work in isolated git worktrees to avoid conflicts.

### Session backend
How a polecat's process is hosted. `tmux` runs it in a tmux session on the host; `openshell` runs it in a tmux session inside an OpenShell sandbox (the seat's `backend` setting chooses).

### Sandbox
An OpenShell workload holding one polecat's clone and tmux server, fenced by a policy, named `gt-<rig>-<polecat>` like the tmux session.

### Sandbox profile
A named entry in the town's `sandboxes` block: image, policy file, provider names, cpu, memory, gateway, compute driver. A seat points at one. The `driver` field is described in [OpenShell gateway](openshell-gateway.md#sandbox-profile-driver).

### Town skeleton
The secret-free copy of town metadata a sandbox needs for `gt` and `bd`. Before changing what a sandbox receives, read `RenderSkeleton` in `internal/sandbox/skeleton.go`, which defines the archive contents.

### Crew
Long-lived, named agents for persistent collaboration. Unlike ephemeral Polecats, Crew members maintain context across sessions and are ideal for ongoing work relationships.

## Work Units

### Bead
Git-backed atomic work unit stored in Dolt. Beads are the fundamental unit of work tracking in Gas Town. They can represent issues, tasks, epics, or any trackable work item.

### Formula
TOML-based workflow source template. Formulas define reusable patterns for common operations like polecat work, code review, or deployment.

### Protomolecule
A template class for instantiating Molecules. Protomolecules define the structure and steps of a workflow without being tied to specific work items.

### Molecule
Durable chained Bead workflows. Molecules represent multi-step processes where each step is tracked as a Bead. They survive agent restarts and ensure complex workflows complete.

### Wisp
Ephemeral Beads destroyed after runs. Wisps are lightweight work items used for transient operations that don't need permanent tracking.

### Hook
A special pinned Bead for each agent. The Hook is an agent's primary work queue - when work appears on your Hook, GUPP dictates you must run it.

### Story point
A Fibonacci size of a bead's polecat time. `sp:N` is the estimate label. The [Story points](reference.md#story-points) section says who writes each story-point label and when.

## Workflow Commands

### Slinging
Assigning work to agents via `gt sling`. When you sling work to a Polecat or Crew member, you're putting it on their Hook for execution.

### Nudging
Immediate text sent to a running session with `gt nudge <target> [message]`. A nudge reaches a session, not the operator. To reach the operator, an agent runs `gt escalate`, which files a bead and notifies the people its severity routes name in the town's `escalation` settings (email, SMS or another contact), or writes a bead comment.

### Handoff
Agent session refresh via `/handoff`. When context gets full or an agent needs a fresh start, handoff transfers work state to a new session.

### Patrol scan
The daemon's per-rig Go tick: restarts a polecat whose session is dead while it holds work, closes orphaned molecules, and returns a gone polecat's work bead to the ready queue with its surviving branch recorded. It replaced the retired witness and deacon patrol agents.

## Supervision

### Canary settings file
A single settings file synced first, before a rollout to every other target. Catches a sync round-trip that silently drops or corrupts fields on the one canary before it ever reaches everyone else.

### Field provenance (Live / Recorded / Unknown)
The tag on every field of a Summary: Live (measured this cycle from the real artifact), Recorded (read from a store another actor wrote, such as a bead status), or Unknown (could not be measured). A Recorded value is a count of the store, never of reality.

### Pair probe
A live-fire check that exercises both a shape that must be blocked and a shape that must be allowed, so a guard that has started denying (or permitting) everything is caught rather than only the one-sided case.

### Probe-path rule
A probe's result counts only if the probe entered through the same production entry point, with the same inherited environment, as the real system. A probe that takes a shortcut path proves nothing about the real one.

### Progress counter
A monotonic counter carried alongside a heartbeat timestamp (e.g. HeartbeatCount) so readers can tell "fresh" from "advancing" — a clock heartbeat alone proves only that the clock still ticks.

### Self-probe
A check that injects a known event through a component's own production path and verifies the expected reaction, rather than trusting a clock-only heartbeat.

### Summary
Any status report a human or acting role consumes to make a decision — a doctor report, a patrol heartbeat, a status mail. Its fields are provenance-tagged Live, Recorded, or Unknown.

### Supervisor
Any producer of a Summary: monitor scripts, doctor checks, the patrol scan, the hourly report. Provenance and liveness rules apply to all of them, not just a dedicated watchdog role.

---

*This glossary was contributed by [Clay Shirky](https://github.com/cshirky) in [Issue #80](https://github.com/steveyegge/gastown/issues/80).*
