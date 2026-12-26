# Dispatch holds

A **dispatch hold** is a decision recorded on a bead's own record that takes it
off the automatic dispatch path, so a dispatcher's default sling does not
override it. `internal/dispatch` defines the vocabulary
(`DispatchHoldFields`, `OperatorReservation`); this page is the write form, and
which automatic path reads which marker.

## The markers

| Marker, as written | Field it is written in |
|--------------------|------------------------|
| `deferred`, `pinned` | status |
| `operator` | label |
| a person's handle (`operator`, `Test Operator`, `overseer`) | assignee |
| `needs-pro`, `overseer-only`, `operator-only`, `needs-overseer`, `needs-operator`, `gt:needs-overseer`, `gt:needs-operator`, `needs-split`, `gt:unvetted` | label |
| `hold:<ruling>` (`hold:decision`, `hold:vet`, `hold:order`) | exact lower-case label prefix; holds only an open, unassigned bead |
| `do not redispatch` | design or notes |

The markers are machine-read, so write one exactly as listed. A label matches
however it is typed (case-insensitive). The old `human-only`, `gt:needs-human`
and `needs-human` labels still hold the same way until they are retired. A prose
marker holds only where it is asserted — at the start of a line, past any `#`,
`>`, `-`, `*`, `+` or backtick in front of it — with case, hyphens, underscores
and spaces folded, so
`- do not redispatch` and `do not re-dispatch` both hold while a note that only
quotes the wording does not.

## The operator reservation

`operator` and a human assignee are the operator reservation: work the person
means to do by hand. Every agent is addressed by a slash-qualified address
(`gastown/polecats/onyx`, `gastown/crew/<name>`), so any other assignee is a
person. `gt sling` refuses one without `--force` (gt-21pl0), and
every automatic dispatcher skips it.

## Who reads a hold

**patrol_scan restart.** The daemon's `patrol_scan` tick asks
`dispatch.DispatchHoldFields` about the hooked bead of a polecat it is about to
restart (internal/daemon/patrol_scan.go), so a session it would otherwise raise
against held work stays down (gt-n38c6). The read covers status, labels,
assignee, design and notes; comments are not part of the rule (`bd show --json`
omits them).

**Spec dispatcher.** `gt spec dispatch`, the daemon's `spec_dispatch` tick,
filters its candidates in `specdispatch.Eligible`
(internal/specdispatch/dispatch.go): a bead is held when its status is not
`open` (so `deferred`, `pinned`, `hooked` and `in_progress`), when it carries
any assignee, when it wears `gt:ready-to-land`, `split` (its work moved to
children), `spec-dispatch-failed`, `crew-only` (a person hand-labels a bead only
they land) or a runtime-family label, or when `dispatch.DispatchHoldFields`
asserts a hold on its fields: the table above, read rather than copied
(gt-lxxo4).

`needs-pro` was the retired pro seat's selector. With the reserved seat gone,
nothing lifts the table's hold on it, so a `needs-pro` bead is held like any
other marker (gt-kr91q).

The dispatcher also holds a bead whose notes carry a live `READY TO LAND`
block, one no `LANDING RECORD` and no `MERGE REJECTION` follows (gt-kr5xv).
`gt done` writes the block and the `gt:ready-to-land` label in one update, and
the block is the half that survives a label that goes missing (gt-q6zoo). The
tick names such a bead in its skip line. Withdrawing a submission needs a
`MERGE REJECTION` block in the notes: removing the label and adding a comment
leaves the block live.

A bead labeled `sweep-untraced` — a red-sweep bead whose test failure's cause is not
traced yet — waits up to 45 minutes from its creation, the dispatcher's skip line naming
the UTC end time. It ends by itself then, or sooner once the cause is in the bead and the
label removed; a sweep-red or sweep-no-result hold record (or an unreadable one) ends it
at once. `gt sling` by hand is unaffected.

**Dispatchable-work fold.** The ready board's dispatchable-work predicate skips
any bead `dispatch.OperatorReservation` names (internal/cmd/dispatchable_work.go),
so an operator-labeled or human-assigned bead is never counted as work a
dispatcher could pick up.

**gt sling.** Refuses, without `--force`: a bead reserved for the operator, a
`deferred` bead, and a `pinned`, `hooked` or `in_progress` bead whose holder's
session is still live. Those guards read the bead once, before the spawn, and
a spawn plus a formula takes seconds — so the dispatch reads the bead again at
the claim, with nothing left but the hook write, and refuses a hold written in
that window: whatever `dispatch.SlingHoldFields` asserts over its labels,
assignee and prose, plus the `deferred` status the guard above already tests
under the same `--force`. Without that read the hook write overwrites the hold,
and a polecat is hooked onto work the town reserved for a person (gt-0k7kb).
`SlingHoldFields` reads no other status, because the guards above own those with
`--force`'s semantics, and drops `needs-pro`: a sling is already given its
target, so a bead wearing the selector of the seat it is going to is being
routed, not held.

## Releases

Release a hold by editing the field that carries it: clear the label, reassign
to an agent, set the status back to `open`, or remove the prose. A comment
carries no hold — no automatic path reads one — so write a hold in notes or
design to give it a reader.
