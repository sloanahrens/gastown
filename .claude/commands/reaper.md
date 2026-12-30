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
| max_closes | 20 | Auto-close candidates in one database before the run is refused |
| open_wisp_alert | 2x baseline and +200 | Open-wisp growth that warns; the alert measures growth, not size |
| host / port | the town's Dolt endpoint | Dolt server address; port is 0 with no town, so pass --port there |

The age defaults are the daemon job's own (`defaultWispMaxAge`, `defaultWispDeleteAge`, `defaultMailDeleteAge` and `defaultStaleIssueAge` in `internal/daemon/wisp_reaper.go`); the stale age is 30 days because a shorter one closes durable agent beads. The alert constants are `AlertGrowthFactor` and `AlertGrowthFloor` in `internal/reaper/alert.go`; the host and port come from the town's Dolt endpoint (`defaultReaperEndpoint` in `internal/cmd/reaper.go`).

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

This lists the production databases on the Dolt server. Run Steps 3–6 once per database it prints; do not assume a fixed set of names.

### Step 3: Scan each database for candidates

For each database returned in Step 2:

```bash
gt reaper scan --db=<name> \
  --max-age=24h --purge-age=168h \
  --mail-age=168h --stale-age=720h \
  --json
```

Inspect the JSON output:
- `reap_candidates`: wisps eligible for closing
- `purge_candidates`: closed wisps eligible for deletion
- `stale_candidates`: issues eligible for auto-close
- `mail_candidates`: closed mail eligible for deletion
- `open_wisps`: total open wisp count
- `anomalies`: array of detected problems

The open-wisp warning measures growth, not size: it fires when the count reaches twice its baseline and rises by at least 200 on the same number of databases.
If no candidates found across all databases, report "nothing to reap" and stop.

### Step 4: Reap stale wisps

For each database with reap candidates:

```bash
gt reaper reap --db=<name> --max-age=24h --json
```

Add `--dry-run` when the command was invoked with `--dry-run`.

**IMPORTANT**: Scan/reap count mismatch is NORMAL (other agents close wisps concurrently).
Do NOT escalate scan > reap mismatches. Only escalate actual errors.

### Step 5: Purge old closed wisps and mail

For each database with purge candidates:

```bash
gt reaper purge --db=<name> \
  --purge-age=168h --mail-age=168h --json
```

Add `--dry-run` when the command was invoked with `--dry-run`.

Inspect `anomalies` in each result; escalate any the purge reports.

### Step 6: Auto-close stale issues

For each database with stale candidates, first run the dry run:

```bash
gt reaper auto-close --db=<name> --stale-age=720h --dry-run --json
```

It prints `preview_hash` for that database's candidate set. Then, unless the command was invoked with `--dry-run`, run the live sweep with that hash:

```bash
gt reaper auto-close --db=<name> --stale-age=720h --preview=<hash> --json
```

A live run without `--preview`, or with a hash that no longer matches the candidate set, is refused. Auto-close also refuses, unless `--force` is passed: a `--stale-age` under 7d (a soft refusal that exits 0 and reports the set the threshold would take), more than `--max-closes` candidates (default 20) in one database, and a daemon patrol config that disarms auto-close (`daemon.patrols.wisp_reaper.auto_close=false` in `settings/config.json`).

Eligibility includes only stale issues past the threshold; auto-close never touches P0/P1 issues, epics, convoys, molecules and other infrastructure issue types, agent beads, plugin receipts, or issues with active dependencies.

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
gt escalate "Reaper anomalies detected" -s MEDIUM -r "<anomaly details>"
```
