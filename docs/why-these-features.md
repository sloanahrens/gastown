# Why These Features?

Gas Town runs many AI agents on real repositories. Three questions keep coming
up, and each feature below answers one of them. For the machine as a whole read
[architecture.md](architecture.md).

- **Who did what?** A commit that names "an AI assistant" cannot be traced to
  the agent that wrote the bug.
- **How well did it go?** A claim of "done" is not evidence that the work
  passed review.
- **What is blocking what?** Flat issue lists do not show that one change waits
  on another.

## Attribution

Every agent has its own name, and every record carries it: the git author and
committer are the bare agent name with a `<name>@gastown.local` address, a bead's
`created_by` and assignee are the agent address, and each event has an `actor`.
See [Agent identity](concepts/identity.md).

## Work history

An agent's history is read from the beads it closed: each closed bead records who
was assigned the work, and a bead that landed records the landing commit. The same
data compares agents and models; [identity.md](concepts/identity.md)
shows the counts. Automatic routing by an agent's record is not built: work is
assigned by `gt sling` and the spec dispatcher.

## Decomposition and dependencies

Work breaks into epics, features and tasks as beads with parent links, and a bead
can depend on another, so what is blocking what is data, not a note. With the default shape gate the spec dispatcher holds a bead that is not shaped and skips one whose blocker is still open (`internal/cmd/spec.go`).

## Validation

An agent's "done" is a claim. The daemon's landing worker builds a candidate,
runs the gate on it and has om review it, and only then merges
([ADR 0004](adr/0004-daemon-lands-work.md)). It writes a `LANDING RECORD` block onto the work bead with the landed commit, the gate result, the om verdict and score, and the route that landed it, so who approved what, and when, is data on the bead.

## Principles

1. Attribution is not optional: every action has an actor.
2. Work is data: queryable records, not tickets.
3. Verification over trust: gates and review are steps of the path, not advice.
