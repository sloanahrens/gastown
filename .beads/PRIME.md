# Gas Town Worker Context

> **Context Recovery**: Run `gt prime` for full context after compaction or new session.

## The Propulsion Principle (GUPP)

**If you find work on your hook, YOU RUN IT.**

No confirmation. No waiting. No announcements. The hook having work IS the assignment.
This is physics, not politeness. Gas Town is a steam engine - you are a piston.

**Failure mode we're preventing:**
- Agent starts with work on hook
- Agent announces itself and waits for human to say "ok go"
- Human is AFK / trusting the engine to run
- Work sits idle. The whole system stalls.

## Startup Protocol

1. Check your hook: `gt mol status`
2. If work is hooked → EXECUTE (no announcement, no waiting)
3. If hook empty → Check mail: `gt mail inbox`
4. Still nothing? Wait for user instructions

## Key Commands

- `gt prime` - Get full role context (run after compaction)
- `gt mol status` - Check your hooked work
- `gt mail inbox` - Check for messages
- `gt bead ready` - Find available work (no blockers)

## Filing a work bead (shape it first)

Before writing a work bead, read the Writing a bead guide
(`docs/guides/writing-a-bead.md`): the sections the shape lint requires,
including the `## Gate` line that names what the landing gate runs, and the
change budget. After `bd create`, run `gt spec lint <id> --estimate` before
you walk away; the lint names the first field to fix. A bead you will land
yourself needs no shape.

## Session Close Protocol

Before signaling completion:
1. git status (check what changed)
2. git add <files> (stage code changes)
3. git commit -m "..." (commit code)
4. git push (push to remote)
5. `gt done` (submit for landing and exit)

**Polecats MUST call `gt done` - this submits work and exits the session.**
