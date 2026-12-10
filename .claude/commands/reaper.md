---
description: Run the wisp reaper — scan, reap, purge, and auto-close stale beads across all Dolt databases
allowed-tools: Bash(gt reaper:*), Bash(gt escalate:*), Bash(gt dolt status:*)
argument-hint: [--dry-run]
---

# Wisp Reaper

Reap stale wisps and close stale issues across all production Dolt databases.
Runs the same cycle as the daemon's `wisp_reaper` job, on demand.

Arguments: $ARGUMENTS
If `--dry-run` is passed, report counts without making changes.

## Configuration Defaults

| Parameter | Default | Description |
|-----------|---------|-------------|
| max_age | 24h | Wisps older than this are reaped (closed) |
| purge_age | 168h | Closed wisps older than this are purged (deleted) |
| stale_issue_age | 720h | Issues stale longer than this are auto-closed |
| mail_delete_age | 168h | Closed mail older than this is purged |
| alert_threshold | 3000 | Open wisp count that triggers escalation |
| dolt_port | 3307 | Dolt server port |

The values are the daemon job's own (`defaultWispDeleteAge`, `defaultMailDeleteAge` and `defaultStaleIssueAge` in `internal/daemon/wisp_reaper.go`); the stale age is 30 days because a shorter one closes durable agent beads (gt-2qzr).

## Execution Steps

### Step 1: Verify Dolt server health

```bash
gt dolt status
```

If the server is unhealthy or unreachable, STOP and escalate:
```bash
gt escalate "Reaper blocked: Dolt server unhealthy" -s HIGH
```

### Step 2: Discover databases

```bash
gt reaper databases --json
```

This lists all production databases on the Dolt server.
Expected databases: `hq`, `beads`, `gastown` (and any rig-specific DBs).

### Step 3: Scan each database for candidates

For each database returned in Step 2:

```bash
gt reaper scan --db=<name> --port=3307 \
  --max-age=24h --purge-age=168h \
  --mail-age=168h --stale-age=720h \
  --json
```

Inspect the JSON output:
- `reap_candidates`: wisps eligible for closing
- `purge_candidates`: closed wisps eligible for deletion
- `open_wisps`: total open wisp count
- `anomalies`: array of detected problems

If `open_wisps` exceeds 3000 across all databases, note for escalation.
If no candidates found across all databases, report "nothing to reap" and stop.

### Step 4: Reap stale wisps

For each database with reap candidates:

```bash
gt reaper reap --db=<name> --port=3307 --max-age=24h [--dry-run] --json
```

**IMPORTANT**: Scan/reap count mismatch is NORMAL (other agents close wisps concurrently).
Do NOT escalate scan > reap mismatches. Only escalate actual errors.

### Step 5: Purge old closed wisps and mail

For each database with purge candidates:

```bash
gt reaper purge --db=<name> --port=3307 \
  --purge-age=168h --mail-age=168h [--dry-run] --json
```

Watch for `dolt_commit_failed` anomalies — purged data may not persist.

### Step 6: Auto-close stale issues

For each database with stale candidates:

```bash
gt reaper auto-close --db=<name> --port=3307 \
  --stale-age=720h [--dry-run] --json
```

Auto-close NEVER touches: P0/P1 issues, epics, or issues with active dependencies.

### Step 7: Report

Print a summary in this format:

```
## Reaper Report

**Databases scanned**: N
**Wisps reaped**: N (stale open wisps closed)
**Wisps purged**: N (old closed wisps deleted)
**Mail purged**: N (old closed mail deleted)
**Issues auto-closed**: N (stale issues past 720h)
**Open wisps remaining**: N
**Anomalies**: <list or "none">
```

If anomalies were found:
```bash
gt escalate "Reaper anomalies detected" -s MEDIUM -m "<anomaly details>"
```
