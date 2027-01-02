> Status: current (2026-11). The guide a filer reads before writing a work bead: the five required sections, the `## Files` and `## Interfaces` syntax, and the six lessons the gt update epic taught.

# Writing a bead

`gt spec lint <id>` checks one work bead before the dispatcher spends a seat. It
reads the five sections, the acceptance list and the Size, and checks the repo
files the bead names; the bead's type and labels do not decide whether it is
checked. A refusal names the field to fix. For the command, its exit codes and
when the dispatcher holds a bead, read
[Spec dispatcher](spec-dispatcher.md).

## The five sections

| Section | What it is for |
|---|---|
| Goal | What the bead must achieve, and the exact names other beads may rely on. |
| Constraints | The repo files the bead creates and modifies, and the behaviour and limits the work must respect. Without a `## Files` section, the path check reads the files named here. |
| Out of scope | What this bead leaves to another bead, so a reader does not wander into it. |
| Gate | The command that proves this bead's acceptance boxes. |
| Size | `One worker, one landing, about 20 minutes.` The lint reads the words "one worker"; a bead labeled `overseer-only` or `operator-only` may instead say "one session of the overseer" or "one session of the operator". |

The acceptance list carries one to six boxes, three to six preferred, each a
claim a polecat can check alone. An item names what to observe, usually the
test that observes it. The lint refuses an item that names a container or a
live town (gt-hgt9j.3); those steps belong in the Gate. More than six items
route the bead to the planner instead of a seat.

## Boxes when a seat runs nothing

A seat runs nothing: the landing gate runs every build, lint, test and check. A box
names the behaviour and the test or command that proves it. A seat ticks it when it
has written the named test and the code as the box states them; the gate is the
proof, and a red gate unticks it. Where a bead's text or a box asks to see a test
fail, run a mutation or show a red, the seat writes the test so that it would fail
in that case and ticks on that: it does not run it and never writes that it did. A
box may not ask for pasted output, a red line, a dry run or any other record of a
run. A step only a person or a live system can show is not a box; it belongs in the
Gate section as owed by the overseer.

A test speed-up bead names the coverage before and after, and for every check it
keeps names a test row that feeds it the broken case and asserts the refusal; the
landing gate running that row is the proof, and no seat runs anything.

## Change budget

The Size section states the budget on one line:

```text
Change: at most N added lines in M files.
```

`gt done` refuses past 200 added lines on a first pass and past 400 on a rework.

N counts every added line, tests included, and M counts the files the diff
touches. A bead that cannot fit its budget is split by package or by test
group, one deliverable each. N is at most the
`story_points.lint_budget_max_lines` setting; this town sets it to 200 (ruled
2026-12-31, hq-lmphj). With the key absent or zero, the lint has no maximum.

Count the plan before you state the budget: the rows times the fixtures each
row needs, plus one row (with its fixture) for every error return the change
adds or moves. The presubmit error-branch gate refuses an added error branch
no test drives, and it treats a moved copy of existing code as added. A stated
budget is the measured count of that plan, not an estimate of the code alone;
a filer can copy `Change: at most 90 added lines in 2 files.` counted as 14
code, 4 rows at about 15 lines each and 2 error-return rows at about 8.

Bigger diffs wait longer and need more attempts, so state the lines you count
and split rather than stretch the budget.

## `## Files`

A bead that changes repo files lists them under the section, one `verb: path`
per line. The verbs are lower case:

```markdown
## Files
create: internal/update/state.go
create: internal/update/state_test.go
modify: internal/specdispatch/lint.go
read: docs/guides/spec-dispatcher.md
```

`create` adds a path and needs nothing on the base branch. `modify` and `read`
name a path the base branch holds, or one an open blocker of this bead creates.
A line that is neither blank nor a heading nor `verb: path` is refused with its
line number and text, so a typo is never read as a missing path. A leading
`- ` bullet and backticks around the path are stripped.

When the section is present it is the only source for the path check. A bead
without it keeps the cue grammar in its Constraints, described in
[Spec dispatcher](spec-dispatcher.md).

## `## Interfaces`

A bead lists the identifiers it defines and the identifiers it uses from the
beads it depends on, each list comma-separated:

```markdown
## Interfaces
Defines: Store, Store.Mutate, ErrNoState
Uses: Clock, Dir
```

An identifier is letters, digits, underscore and dot, starting with a letter or
underscore, so `Store.Mutate` is one identifier. A leading `- ` bullet and
backticks around an item are stripped, and repeated `Defines:` or `Uses:` lines
merge in order. A bead's own `Defines:` do not satisfy its `Uses:`; only a bead
it depends on does.

## Check an epic's beads together

`gt spec lint --graph <epic>` reads the epic's children and reports the mistakes
that only show across beads: a name two beads define, a name a bead uses that no
bead it depends on defines, and two independent beads that modify the same file.
It exits 1 on any of those. A test name that two beads list is an advisory and
does not change the exit code. The check reads `Defines:` and `Uses:` from
`## Interfaces`, the `create:` and `modify:` paths from `## Files`, and the
`Test...:` name leading each acceptance box.

## The six lessons

1. **Define every shared name in exactly one bead.** A name another bead imports
   has one defining bead; every other bead lists it under `Uses:`. Two beads
   that each carry the same interface leave later beads choosing between two
   spellings.
2. **Name the test seam for every behaviour a box tests.** "A probe that always
   errors" is untestable until the bead names the seam that injects the error (a
   `Deps` struct with `Clock`, `Sleep`, `Store`, `Probes`; a `Rename` field on a
   store). A box opens with the `Test...:` name where a test is the claim, and
   the Gate's `-run` filter selects it.
3. **State what happens on error.** For any probe, guard, hold, drain, install
   or gc step, say what a failure does, not only what a success does (a drain
   whose seat probe keeps erroring ends the run `aborted` and installs nothing).
   An unstated error path is guessed by the polecat and found by the reviewer.
4. **Check the dependency edges by listing the names each bead uses.** Every name
   on a `Uses:` line comes from a bead this bead depends on; a missing edge is
   a defect only hand reading finds, and `gt spec lint --graph <epic>` now
   refuses the used name that no blocker defines.
5. **Split a bead at about six behaviours.** Count behaviours, not files; seven
   behaviours is more than one worker lands in one small change, and the lint
   routes more than six acceptance items to the planner.
6. **Write the Gate as a command that selects the tests the boxes name**, for
   example `go test ./internal/daemon -run 'ReconcilerCycle|ScheduledMaintenance'
   -count=1`, not the whole package. The landing gate runs the repo's full gate;
   the bead's Gate selects what this diff's boxes need.

## Where the lessons come from

The bead-linting session record, the gt update beads, the refusals the lint
made and the defects only hand reading found, is in git history (see
CHANGELOG); the research page that held it is gone from main.
