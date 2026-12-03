> Status: built. Design: [2026-11-15-dolt-squash-design.md](2026-11-15-dolt-squash-design.md). The task list of 2026-11-15 became beads (gt-whj9al); the code cites its task names (`internal/doltsquash/trigger.go` cites D8, `internal/daemon/maintenance_squash.go` cites the plan for D10). Checked on origin/main 2026-12-02.

# Rolling Dolt squash v2: plan

## Where each task lives

| Task | What | Where |
|---|---|---|
| S1 | backup and archive stop waiting behind landing work | `internal/daemon/maintenance_backup.go`, `maintenance_catchup.go` (a backup still defers for a gc in flight) |
| S2 | `gt dolt archive-now` needs no dispatch hold | `internal/cmd/dolt_archive_now*.go` (no hold refusal remains) |
| D1 | trigger evaluation and the cut | `internal/doltsquash/trigger.go` |
| D2 | BEFORE record and the rebase statements | `rebase.go` |
| D3 | catch-up engine | `catchup.go` |
| D4 | verification | `verify.go` |
| D5 | swap and reconcile | `swap.go` |
| D6 | retention and second verification | `retain.go` |
| D7 | orchestrator with recovery by state | `run.go` |
| D8 | config block `patrols.scheduled_maintenance.squash.*` | `internal/config/daemon_config.go` (`enabled`, `databases`, `keep_days`, the three trigger thresholds) |
| D9 | daemon step | `internal/daemon/maintenance_squash.go` |
| D10 | archive to the cut before the run | `maintenance_squash.go` |
| D11 | integration test from the lab (throwaway Dolt, concurrent writer) | `internal/doltsquash/lab_integration_test.go`, `-tags integration` |
| D12 | docs and supersession | `docs/design/dolt-rolling-squash.md` points here; closing the three superseded beads was the overseer's step |
| R1 | rehearsal on a restored backup, overseer-run | not verified from the repository: read the bead record before enabling the step for `gt` |

## Rules the beads kept

- One package, `internal/doltsquash`, with database access through one small `Exec` interface (one statement per call, so a statement's error is handled where it occurs); every test runs on a fake.
- Pure Go with table tests: no network, no sleeps, an injected clock; no new shell or Python logic, no new `GT_` reads.
- The squash is enabled for `gt` only after a clean rehearsal on a restored backup.
