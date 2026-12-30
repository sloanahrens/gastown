> Status: built (2026-11 to 2026-12); the live spec of `internal/doltsquash` and `internal/daemon/maintenance_squash.go`, which cite "Trigger" and step N of "The run" by number. Approved by the operator in a grilling on 2026-11-15 (Q1 to Q8) and measured on scratch databases the same day. The plan's tasks are bead gt-whj9al. Whether the step is enabled for `gt` in the live town config was not checked; it is off by default.

# Rolling Dolt squash v2: no operator, no drain, no hold

It replaces the "First manual run" of the 2026-11-01 design, whose preconditions and ceremony it removes; "Recovery by swap state" below holds its exact recovery commands.

## Why it changed

The 11-01 design squashed once, by hand, with the operator at the swap, the town drained, a dispatch hold set, writers paused, a fresh backup and a zero-behind archive. Measured on 2026-11-15, most of that was ceremony and one step did not work:

- **Step 5 squashed nothing.** Inside a rebase session `dolt_log` shows only the base, so a filter on it selects no row and every commit stays a `pick`. Reading the list from `dolt_log('main')` works: 12,002 commits became 6,002 with identical table hashes.
- **"Zero behind" cannot be met by day.** The squash discards only commits older than seven days, so only those need archiving.
- **Maintenance starved.** Backup and archive deferred behind landing passes, and about 300 landings a day leave almost no quiet moment. Now only the gc and the squash wait, and only on hard holds (Q5).
- **Presence adds nothing.** The per-table hash comparison proves the squashed history right, exactly; the swap moves `main` in place with no rename.

## What stays and what goes

| 11-01 barrier | Verdict | Replacement |
|---|---|---|
| Operator at the swap | removed | automatic verification, `main-pre-squash` kept 48 hours, a second verification before it is dropped |
| Dispatch hold, drained town, writers paused | removed | catch-up replay and a swap at a quiet tip (no server-side pause exists; a global `read_only` does not stop a root writer) |
| Archive at 0 behind | replaced | the archive reaches the cut date for the database being squashed |
| Backup under six hours old | replaced | the last nightly backup finished within 24 hours, and `main-pre-squash` is the first restore path |
| Morning window, no tracker flip, local server | removed | the gc and the squash are SQL (`CALL dolt_gc(...)`, `DOLT_RESET`, `DOLT_COMMIT`, `DOLT_CHERRY_PICK`) run over the pod's connection; a tracker flip only must not run in the same minutes, which the run marker enforces |
| A verified copy of the old history until the new one is verified | **kept** | `main-pre-squash` and the nightly backup |
| Never rebase `main` in place | **kept** | work on `compact-work`, then swap |
| One run at a time; a dead run's branches never deleted blindly | **kept** | run marker and the dead-run check |

## Trigger (Q1)

The squash is not scheduled for a chosen day. A daily check, outside the
landing-pass gate, reads four numbers per enabled database and does nothing
until one trips:

- the last nightly backup's size over 5 GiB,
- its duration over 5 minutes,
- the daemon's `bd`-style query p95 over 200 ms,
- the commit count (a proxy for the first when the size cannot be read).

All thresholds and `keep_days` (7) are settings. Measured on 2026-11-15 none is
near: `gt` is 1.6 GB, a backup takes 7 seconds, latency is 4 ms, growth is 0.1 to
0.15 GB a day.

## The run

Per database, `gt` first. The daemon runs it over its Dolt connection, one SQL
statement at a time from Go, so a statement's error is handled where it occurs
(a SQL batch stops at its first error, which the lab hit). The squash is one
commit at the cut and picks from it rather than one rebase statement, because a
statement longer than `read_timeout_millis` is canceled (gt-b1iwpa).

1. **Decide.** A trigger tripped, no run in the last 24 hours, no `compact-*`,
   `main-pre-squash` or `main-pre-squash-kept` branch left by a dead run (a dead
   run is recovered by state, never deleted blindly), the run marker free, the
   nightly backup finished within 24 hours.
2. **Archive to the cut.** The cut date is now minus `keep_days`. The archive pass
   for the database runs until it reaches that date. It is bounded and needs no hold.
3. **Record BEFORE.** The main tip, per versioned table the row count and
   `dolt_hashof_table`, the commit count.
4. **Squash at the cut.** `compact-base` at the initial commit, `compact-work` at main's
   last commit at or before the cut, `C`. `DOLT_RESET('--soft','compact-base')` on
   `compact-work`, then one `DOLT_COMMIT` dated as `C`: one commit holds main's tree
   at the cut and stands for every commit from the initial one through `C`. No rebase
   is sent. Writers keep writing to `main` throughout. Before the picks of step 5 the
   run lets a commit pause on constraint violations instead of rolling back
   (`dolt_allow_commit_conflicts`, `dolt_force_transaction_commit`). The history is not
   foreign-key consistent commit by commit (gt-b1iwpa), so a pick can violate a key
   that only a later commit in the replay satisfies; step 5 clears those records. A
   cleared record is a `dolt_constraint_violations` row, never a data row.
5. **Catch up.** Commits that landed on `main` meanwhile are cherry-picked onto
   `compact-work` in passes bounded by recorded tips: pass `n` picks
   `P..tip_n` and sets `P = tip_n`. `P` starts at `C` from step 4, so the first
   pick is the first commit after the cut. A pick that reports `nothing to commit`
   is benign; one that reports `uncommitted changes` is retried (the working set
   belongs to the branch, so a writer's in-flight insert blocks a pick). Passes
   repeat until the unpicked tail is empty at a tip that has held still for 300 ms;
   the town commits about once every 25 seconds, so such a tip is nearly always
   there. A pick that reports only foreign key violations is cleared the same way
   and continued once, for the reason in step 4. A pick that still reports a data or
   schema conflict, or a violation of another type, is aborted and stops the run.
6. **Verify.** On `compact-work`, per table the row count and hash equal `main`'s at
   the last picked tip; exactly one commit at or before the cut remains; the commits
   newer than the cut are present one for one. A failed verification deletes
   `compact-work` and `compact-base`, leaves `main` untouched, and raises an item.
   Then the constraint check, still before the swap:
   `DOLT_VERIFY_CONSTRAINTS('--all', '--output-only')` on compact-work must report
   zero violations. A count above zero, or a check that does not answer, also deletes
   both work branches and stops the run with `main` untouched.
7. **Swap.** Check out `main`. Copy `main` to `main-pre-squash`, copy that to
   `main-pre-squash-kept`, run `CALL DOLT_RESET('--soft','compact-work')` on
   `main`, and delete `compact-work`. No branch is renamed: a rename lost the
   ignored tables and moved the default branch to the old history, as a proof run
   on 2026-12-14 showed. The soft reset moves only `main`'s ref, so its working
   set, ignored rows included, stays in place. Commits that land after the
   verified tip keep their content in main's working set but lose their own
   history entries, which a squash accepts. When the old main gained commits
   after the verified tip, the swap checks that the window's tables still differ
   from the squashed tip in the working set; a table that no longer differs stops
   the swap with an error naming it. `main-pre-squash-kept` is held from before
   the reset until that check passes or there is no tail: any failure or death
   leaves it, and the next swap stops on the existing branch until a person reads
   and deletes it. Rollback: on `main`, `CALL DOLT_RESET('--soft','main-pre-squash')`.
8. **Read the kept copy.** With the kept copy's tip hash,
   `SELECT COUNT(*) FROM dolt_log('main') WHERE commit_hash = '<tip>'` answering
   1 means `main` never moved and the branch can be deleted; 0 means `main` was
   moved, so compare the branch with `main` before deleting it.
9. **Retain.** `main-pre-squash` stays 48 hours. Then a second verification: for
   the twenty newest commits present on both, the table hashes `AS OF` each are
   equal. Only then drop `main-pre-squash` and `compact-base`; a mismatch keeps
   both branches. Retention never drops `main-pre-squash-kept`.
10. **Reclaim.** The existing gc step (hard holds only) runs `dolt_gc('--full')`;
    the squash frees nothing until it does (370 MB to 101 MB in 2.3 s in the lab).

Before its first step a run applies the recovery table below to any branches a dead
run left. When `compact-work` and `compact-base` exist and the stopped run has a resume
point whose stored cut is at most 7 days older than this run's cut, recovery keeps both
and the run continues from the last pick: it skips the squash, catches up from the
stored point and verifies with the stored cut. A pick or context error leaves the work
branches; a failed verification or constraint check deletes them.

Recorded per run: a ledger line (commits before and after, durations of the squash
(the ledger still names it `rebase`), catch-up and swap, tail length, retries) and
`maintenance_state.json`.

## Recovery by state

| State | Recovery |
|---|---|
| Before the swap (steps 3 to 6), resumable: `compact-work` and `compact-base` exist and a resume point's stored cut is at most 7 days older than this run's cut | keep both and resume from the last pick |
| Before the swap (steps 3 to 6), otherwise | drop `compact-work` and `compact-base`; `main` is untouched |
| After the swap, `compact-work` exists and `main` holds its tip | drop `compact-work`; `main-pre-squash` and `compact-base` stay for the retention check |
| `main`, `main-pre-squash` and `compact-work` exist, `main` holds `main-pre-squash`'s tip | drop `main-pre-squash`; then keep or drop the work branches as the before-swap rows do |
| `main`, `main-pre-squash` and `compact-work` exist, `main` holds neither tip | keep every branch; raise an item |
| After the swap, no `compact-work` | keep the new `main`; `main-pre-squash` stays until the retention check passes; restore from the nightly backup only on a failed second verification |
| `main-pre-squash-kept` exists | keep it; the next swap stops on it until a person reads it as step 8 says and deletes it |
| A dead run found at the next check | recover by the branch state above, then raise a high item |

## Recovery by swap state

"Recovery by state" above names the state and the branch to restore; this table keeps the exact commands and the check that proves the recovery worked. The record every check compares against is the BEFORE record, taken before the swap: the main tip, each versioned table's row count and `dolt_hashof_table`, and the commit count (step 3). Find the state first: `SELECT name, hash FROM dolt_branches ORDER BY name;` and compare `dolt_hashof('main')` with the BEFORE tip. Every row ends with an escalation (high; critical from S3 on).

| State | What exists | Commands, in this order | Check that proves it |
|---|---|---|---|
| S0: before the swap | `main` (original), possibly `compact-base`, `compact-work` | If a rebase session is open or died (`SELECT COUNT(*) FROM dolt_rebase` on `compact-work` answers, or docs/dolt-history-offline.md's check says so): `CALL DOLT_REBASE('--abort');` first. Then `CALL DOLT_CHECKOUT('main'); CALL DOLT_BRANCH('-D','compact-work'); CALL DOLT_BRANCH('-D','compact-base');` | `dolt_hashof('main')` equals the BEFORE tip; `dolt_branches` lists only `main` |
| S1: after the first rename, before the second | NO `main`; `main-pre-squash` (original); `compact-work`, `compact-base` | `CALL DOLT_BRANCH('-m','main-pre-squash','main');` then drop `compact-work` and `compact-base` | `dolt_hashof('main')` equals the BEFORE tip; every table's `dolt_hashof_table` equals the BEFORE record; `bd list --limit 1` answers |
| S2: after the swap, its verification pending or failed | `main` (SQUASHED), `main-pre-squash` (original), `compact-base` | First `CALL DOLT_BRANCH('-m','main','main-squashed-FAILED');` THEN `CALL DOLT_BRANCH('-m','main-pre-squash','main');` (reverse order: the squashed branch is renamed, never deleted, before the original is back); drop `compact-base`; keep `main-squashed-FAILED` until the failed verification is explained | `dolt_hashof('main')` equals the BEFORE tip; table hashes equal the BEFORE record; `main-squashed-FAILED` still exists |
| S3: swap verified, before the old history is dropped | `main` (squashed, verified), `main-pre-squash` (original), `compact-base` | Re-run the BEFORE counts and hashes on `main` against the saved record. If every one matches, drop `main-pre-squash` and `compact-base`. If any differs, or the BEFORE record is gone, treat it as S2 (the original is kept) | the saved record and `main` agree on every table before `main-pre-squash` is dropped; after the drop `dolt_branches` lists only `main` |
| S4: after the old history is dropped | `main` (squashed, verified); the original history is gone | No branch recovery exists. Restore `gt` from the nightly backup per docs/dolt-restore.md: `~/gt-backups/dolt/<date>/gt`, `finished` no more than 6 hours before the run began | the restored `gt` matches the BACKUP's own record, not the BEFORE record (the backup can be up to 6 hours older than the run, so the two differ by every write since): its tip and per-table `dolt_hashof_table` values as recorded when the backup finished (the manifest, or a hash taken on the copy before use); the writes between the backup and the run are not in it, and are replayed from the JSONL backup repository (its 15-minute commits) only on the operator's decision; escalate critical |

Why this order: `DOLT_BRANCH('-m', old, 'main')` fails while a branch named `main` exists, so with both branches present the squashed one must be renamed away first; renaming (not deleting) keeps both histories reachable until the original is checked.

## Rollout (Q7)

Off by default. It is enabled for `gt` only after it has run on a restored copy of
the last nightly backup in a scratch container (the restore path in
`docs/dolt-restore.md`), with table hashes equal and the timings and sizes written on
its bead. The small databases wait for their own trigger.

## Starvation fix, separately and first (Q5)

Backup and archive only read. They stop waiting behind landing passes; only the gc and
the squash, which write, wait, and only on the hard holds. This is its own bead and
needs nothing else.

## Out of scope

Squashing other databases before they trip a trigger; an unattended gc of another
kind; the bd container program (`gt-2zigh5`), which does not gate any of this.

## Open

Whether `bd` clients behave across the soft reset exactly as the lab writer did (a
persistent session continued on the new `main` by name) is the one thing the lab
cannot show; the rehearsal on the restored copy runs the real `bd` against it.
