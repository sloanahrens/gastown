> Status: in progress. Design: [2026-11-15-agent-bead-retirement-design.md](2026-11-15-agent-bead-retirement-design.md). The task table of 2026-11-15 (P1.1 to P5.4) was replaced by beads; the label `agent-bead-retire` is the live list (`bd list -l agent-bead-retire`). `internal/seatfacts` cites this page for task P1.5. Checked 2026-12-02.

# Retiring the agent identity beads: plan

The plan had five waves, each filed as its predecessors landed so a bead never named a function that did not yet exist. The beads actually filed are finer than the tasks (about 260 carry the label), but the waves held:

1. **Additive.** The intent record learned the finished-turn facts; `gt done` writes them; `internal/seatfacts` compares record and bead; the readers shadow-compare (P1.1 to P1.7). Done.
2. **Cut the decision readers over** (P2.1 to P2.4): the patrol scan's agent record, the pool and seat cap reads, the polecat manager, the reaper's MR protection. Largely done; the open beads below finish it.
3. **Stop the writers** (P3.x): the supervisor mirror, `gt done`, `gt sling`, the polecat manager, the overrun guard, `gt agent pause`, `gt agent state`, the notification level and mute reads. Done; the memo is the exception (gt-cc2cag).
4. **Display readers and dead code** (P4.x): `gt polecat list`, town status, check-recovery, git-state, the doctor checks. Open: check-recovery reads (gt-ntvu2y, gt-sma1mp and their test-only beads), `gt polecat git-state` (gt-du9cbn), seat-seeding in tests.
5. **Delete.** Overseer steps, attended: read the shadow window (gt-unpwyy), dry run of `reconcile --delete-only` (gt-me56ex), delete the records (gt-y2fe8r). Then the API removal (gt-mqrvpu, gt-lnobre, gt-g80pqi, with gt-w2ud5p first) and the docs (gt-ow4t4w: `docs/concepts/identity.md`, the intent package doc, ADR 0003).

## Rules the beads kept

- Test names carry the prefix `TestAgentBeadRetire`; the bead's gate runs `-run 'AgentBeadRetire'`.
- A reader moved onto the record keeps the fail-closed rule.
- No bead in waves 1 and 2 stops writing the agent bead or changes what is decided.
- Wave 3 does not start until every wave-2 reader has run a full day on the record with no disagreement; after wave 3 the agent bead is stale, so a revert of a wave-2 reader is no longer safe.
- Overseer-owned, outside the repo: the backlog-sweep and check docs exclude `gt:agent` from open-work counts until the records are deleted.
