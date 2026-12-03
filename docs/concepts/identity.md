# Agent Identity and Attribution

Every action in the town is attributed to a named agent: each commit, each bead
update and each event carries the agent's name, so work history can be read per
agent.

## Agent address

An agent's address is a slash-separated path. `config.AgentEnv`
(`internal/config/env.go`) sets it the same way on every spawn path:

| Role | `GT_ROLE` and `BD_ACTOR` | Other variables set |
|------|--------------------------|---------------------|
| Crew | `<rig>/crew/<name>` | `GT_RIG`, `GT_CREW` |
| Polecat | `<rig>/polecats/<name>` | `GT_RIG`, `GT_POLECAT` |

Both roles also get `BEADS_AGENT_NAME` (`<rig>/<name>`), `GT_TOWN_ROOT` and,
when a session name is known, `GT_SESSION`. Set `BD_ACTOR` by hand only for
local testing. The full variable list is in
[reference.md](../reference.md#environment-variables).

## Where the name appears

| Record | Carries |
|--------|---------|
| Git commit | author and committer name = the bare agent name (`toast`), email = `<name>@gastown.local` (`GitIdentityEnv`, `SeatLocalDomain`); git reads them from the environment, so no git config is written and one seat cannot overwrite another's |
| Bead | `created_by` from `BD_ACTOR`; the assignee is the agent address |
| Event log | an `actor` field on each event |

The git, bead and event records above name the agent, not the operator.

## Persistence

A polecat has a persistent name and agent bead but ephemeral sessions and
sandboxes: each work session is a fresh Claude context, and the worktree is
retired after cleanup. See [polecat-lifecycle.md](polecat-lifecycle.md). Work
credit is the agent bead and the landing record on each bead.

## Comparing agents

A bead's `agent:<alias>` label pins it to the seat that works it
(`poolPinnedAgent`, `internal/cmd/sling_pool.go`). The alias is an agent's name,
and the model is in that agent's arguments: `gt config agent list` prints each
agent's `Args`, and the Claude presets carry a `--model` flag there
(`internal/config/cost_tier.go`). An agent with no `--model` flag runs the CLI's
default model, so read the model from the arguments, not from the alias.

Count closed beads per label:

```bash
bd count --status=closed --by-label
# Repeated --label flags are ANDed (bd count --help: "must have ALL").
bd count --status=closed --label=agent:claude-sonnet
bd count --status=closed --label=agent:claude-sonnet --label=rework
```

The `rework` label is current state, not history. A landing or a revert sets it
(`internal/land/land.go`, `internal/landworker/revert.go`), and so does a polecat
handback (`internal/polecat/handback.go`). A requeue, a revert and a `done`
resubmission clear it (`internal/cmd/land.go`, `internal/landworker/revert.go`,
`internal/done/done.go`). The second count is therefore a lower bound on the
beads a landing sent back: a floor on the rework rate, not a measure of
first-pass quality.
