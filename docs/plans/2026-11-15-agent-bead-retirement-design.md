> Status: in progress (2026-11 to 2026-12). Approved by the operator in a grilling on 2026-11-15. The writers are stopped and most readers are moved; what is left is listed in [the plan](2026-11-15-agent-bead-retirement-plan.md). "What is true now" below was checked on origin/main on 2026-12-02.

# Retiring the agent identity beads

The daemon kept one bead per seat name (`<prefix>-<rig>-polecat-<name>`, `<prefix>-<rig>-crew-<name>`), typed `task` with the label `gt:agent`, holding `role_type`, `rig`, `agent_state`, `hook_bead`, `cleanup_status`, `active_mr`, `notification_level` and the exit facts `gt done` wrote. ADR 0003 decided that a seat's intended state lives in one file per seat, "never in the store", and that agent beads are mirrors of it. This work finishes that decision: the facts readers still took from the agent bead move to the intent record, each reader moves with proof that its decision does not change, the writers stop, and the records are deleted once.

## Why

Two sources of truth for "what is this seat doing" caused a run of incidents, each a reader trusting a proxy that had drifted: a done seat restarted forever (gt-bd68); a live seat restarted because `hook_bead` named a closed bead; a dead seat counted against the pool cap (gt-bc9b6, gt-tldj4); a nuke or a failed start leaving the work bead hooked to a dead seat (gt-in9l9, gt-pzq5e); a missing `cleanup_status` blocking cleanup rig-wide (gt-624w); a reaper that closed 102 durable beads, every agent bead among them (gt-2qzr). The records also appear in `bd list` and `bd ready` as open work, because they are `task` beads.

## Decisions (the operator, 2026-11-15)

1. **Extend the intent record** (`internal/intent`) with the finished-turn facts: turn state, exit type, cleanup status, last work bead. It is a file, it works when Dolt is down, and it has one writer per fact.
2. **Shadow-read the decision readers.** For each reader that feeds a liveness, restart or capacity decision, read both sources and log any disagreement for at least two days before the reader is cut over. Display-only readers are cut directly.
3. **Hide the records from work lists in gastown's own tools now**; a default exclusion in the beads fork is a later, cross-rig change.
4. **Delete the rows once, at the end**, with `gt polecat identity reconcile --delete-only`; earlier deletion would race the name-reuse path.
5. **Polecats first, crew last.**

## What is true now (2026-12-02)

- The intent record carries `turn_state`, `exit_type`, `cleanup_status` and `last_work_bead`, plus `slung_bead`, `slung_at` and `turn_ended_at` (`internal/intent/intent.go`).
- `gt done` writes the turn's end to the intent record and appends a TURN END block to the work bead (`recordTurnEnd` in `internal/cmd/done_agent_state.go`); no agent-bead write carries those facts any more. The daemon ingests the note onto the seat's record (`internal/daemon/turnend_ingest.go`, `turnend_pass.go`). This note path is not in the original design: it is how a sandbox seat's facts reach the daemon's record.
- `internal/seatfacts` compares the record with the agent bead for the shadow window.
- The patrol scan, the pool seat read, the seat cap and the sandbox seat end read the record. `gt polecat identity reconcile` accepts only `--delete-only`.
- Still present: the agent-bead create, reopen, reset and listing API (`CreateOrReopenAgentBead`, `ResetAgentBeadForReuse` in two non-test files, `ListAgentBeads` in seven), the memo, some check-recovery and git-state reads, and the records themselves. The remaining beads carry the label `agent-bead-retire` (31 open of about 260, 2026-12-02).

## Target state

A seat's state is the intent record plus the work bead's assignee and status. Nothing reads or writes an agent bead. `role_type` and `rig` come from the seat name. The records, `CreateOrReopenAgentBead`, `ResetAgentBeadForReuse`, the listing helpers and the doctor checks that audit them are gone.

## Field map

| Field | Replacement |
|---|---|
| `hook_bead` | intent `work_bead` (set by `gt sling`) |
| `agent_state` paused, submitted, parked | intent `desired`, `frozen` |
| `agent_state` done, stuck, awaiting-gate | intent `turn_state` |
| exit type, `cleanup_status`, `last_source_issue` | intent `exit_type`, `cleanup_status`, `last_work_bead` |
| `active_mr`, `notification_level`, `role_type`, `rig` | the census of readers is `docs/design/agent-bead-field-readers.md`; the last three are display or derivable from the seat name |

## Safety rules that held

- Additive first, then cut readers over, then stop writers, then delete rows; the delete is an attended step with a dry run first.
- A cut-over reader reads the record and falls back to the bead only when the record has no finished-turn facts, so a seat that predates the change still reads right.
- Fail closed: an unreadable record reads as held, and an unreadable hook is never read as a re-sling (gt-jw437c).

## Out of scope

The tracker program, the no-bead-access polecat plan, the beads fork's default filters, and any change to what `gt done` decides. This work moves where the facts live, not what is decided from them.
