# Restoring a Dolt database from the nightly backup

The daemon's `scheduled_maintenance` cycle takes a backup of every Dolt database,
before its gc, whenever the backup duty is due (about once a night) (gt-8z769.5,
`internal/daemon/maintenance_backup.go`). This page is how to get one back.

## Where the backups are written

The Dolt server runs in the `gt-dolt` container on the Mac. Its bind mount
puts the Mac's `~/gt-backups/dolt` at the same path inside the container, so
each night's copy lands on the Mac's disk. The daemon runs in the pod, and the
pod mounts that same Mac directory as a hostPath at the same path, with
`GT_DOLT_BACKUP_ROOT` set to it. The daemon and the server share one directory.

Who does what:

- The server writes each database's copy into `<date>.partial/<db>`, through
  the `CALL dolt_backup(...)` the daemon sends it.
- The daemon, not the server, writes `backup.json`, renames `<date>.partial`
  to `<date>`, and keeps the newest fourteen nights. Rotation also removes any
  `.partial` directory left behind. It touches nothing else under the root.
- A restore reads the same directory on the Mac. The commands below use
  `~/gt-backups/dolt`, which is that directory when run on the Mac.

## What is on disk

```
~/gt-backups/dolt/
  2026-10-01/
    backup.json      manifest: started, finished, databases, method
    hq/              one Dolt backup per database
    gt/
    ...
  2026-09-30/
  ...                fourteen nights are kept
```

- The root is outside the town (`~/gt`), so nothing that cleans or tests the
  town touches it.
- A directory named for a date is complete: the daemon writes a night into
  `<date>.partial` and renames it only once every database and the manifest
  are in. A `.partial` directory is a night that failed or is in progress;
  never restore from one.
- Each `<db>` directory is a Dolt backup written by
  `CALL dolt_backup('sync-url', 'file://...')` through the running server. It
  holds every branch, the uncommitted working set and dolt_ignored tables
  (events), as of that database's copy. Databases are copied one after
  another, so two databases in one night are minutes apart at most.
- A Dolt backup is not a data directory you can serve as is. It is read back
  with `dolt backup restore`, which builds a normal database directory from it.

The JSONL export each repo commits (`.beads/issues.jsonl`) is the
human-readable current state; the nightly backup is the full-fidelity copy.

**STOP if your `dolt` client is older than the server:** section 2 gives the check; the upgrade is the operator's install (Q83, hq-2lgxl), and nothing below is restored until it is done.

## 1. Pick a night

```bash
ls ~/gt-backups/dolt/
cat ~/gt-backups/dolt/2026-10-01/backup.json
```

Pick the newest night from before the damage. `backup.json` lists the
databases it holds and when it finished.

## 2. Restore into a scratch directory and check it

This touches nothing live. Do it first, every time. The restoring `dolt`
client must not be older than the server:

```bash
dolt version
docker exec gt-dolt dolt version
```

If the client is older than the server (its `dolt version` is lower than `docker exec gt-dolt dolt version`), STOP. Restore nothing, in this section or section 3. The upgrade is the operator's install: Q83 (hq-2lgxl).

Restore under `~/gt/.runtime/dolt-restore`, in this run's own directory
(`$SCRATCH` below): the `rm -rf` lines remove only that, never anything else
kept there. Set a Dolt author under a scratch `DOLT_ROOT_PATH` for this run
only, never on the live server.

```bash
NIGHT=2026-10-01
DB=hq
SCRATCH=$HOME/gt/.runtime/dolt-restore/$NIGHT-$DB-$$
rm -rf "$SCRATCH"
mkdir -p "$SCRATCH/data"
cd "$SCRATCH/data"
export DOLT_ROOT_PATH="$SCRATCH/doltroot"
mkdir -p "$DOLT_ROOT_PATH"
dolt config --global --add user.name "Dolt Restore"
dolt config --global --add user.email "restore@localhost"
dolt backup restore "file://$HOME/gt-backups/dolt/$NIGHT/$DB" "$DB"
```

Serve it on a free port (never 3307, the live server) and query it:

```bash
PORT=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
dolt sql-server --host 127.0.0.1 --port "$PORT" --data-dir "$SCRATCH/data" &
SERVER_PID=$!

dolt --host 127.0.0.1 --port "$PORT" --user root --password "" --no-tls \
  --use-db "$DB" sql -q "SELECT COUNT(*) FROM issues; SELECT COUNT(*) FROM events; SELECT * FROM dolt_log LIMIT 3"

kill "$SERVER_PID"
rm -rf "$SCRATCH"
```

Compare the two counts with the night's entry for `$DB` in `backup.json`: under
`counts`, then `$DB`, `before` is each table's row count as that database's
copy started and `after` is its count as the copy ended, each with `issues`
and `events`. For each table, if `before` equals `after` the restored count
must equal it exactly; otherwise the restored count must lie between the two,
inclusive. A night with no entry for `$DB`, or no `counts` object at all, has
unknown counts, not zero: it cannot be checked this way, so restore a night
that has the entry, or check the rows by hand as below.

If a restored count differs from an equal before and after, or falls outside
the two, the copy is not good. Do not use that night in section 3. Run
`gt escalate -s high "Dolt restore check failed: $DB $NIGHT"` and check an
older night, from step 1.

Check the rows you care about are there. To recover a few rows rather than a
whole database, read them from the scratch server before the `kill` and
`rm -rf` lines above and write them through `bd`.

## 3. Replace a live database (operator only)

Replacing a database under the live server loses every write since that
night. Replace a database only with a night that passed section 2. Do it only with
the operator's approval, with the town down. Collect diagnostics first if Dolt
is misbehaving (`gt dolt status`, `gt dolt dump`, `docker logs gt-dolt --since 1h`;
see `~/gt/CLAUDE.md`). The `dolt backup restore` below is the Mac's own `dolt` writing into `~/gt/.dolt-data`.

Run the stop and start in a Mac terminal, with `docker stop gt-dolt` and
`docker start gt-dolt`. `gt dolt stop` and `gt dolt start` are not used: every
`gt dolt` call from the Mac runs in the daemon pod, which has no docker socket,
so it cannot reach the container.

```bash
NIGHT=2026-10-01
DB=hq
ASIDE=~/gt-backups/replaced-$(date +%Y%m%d-%H%M%S)

gt dolt pause --reason "restore $DB from $NIGHT" --until 1h
docker stop gt-dolt

# Keep the damaged copy, outside the town. Never delete it in place.
mkdir -p "$ASIDE"
mv ~/gt/.dolt-data/"$DB" "$ASIDE/"

cd ~/gt/.dolt-data
command -v dolt
dolt version
dolt backup restore "file://$HOME/gt-backups/dolt/$NIGHT/$DB" "$DB"

docker start gt-dolt
gt dolt status
(cd ~/gt && bd list --limit 1 --json)  # for hq; cd to the rig's repo for a rig database
gt dolt unpause
```

Then bring the town back. The nightly gc's baselines in
`~/gt/daemon/maintenance_state.json` still describe the old copy; the old-gen
trigger may gc the restored database in the next cycle, which is harmless.

## What the backup does not cover

- It is on this machine. Losing the disk loses it too; the JSONL export in
  each repo, pushed to GitHub, is the off-host copy.
- Writes made after a night's copy are only in the live database and the
  next night's backup.
- The Dolt server's own config (`~/gt/.dolt-data/config.yaml` on the host,
  `~/gt/.runtime/dolt-container/config.yaml` for the container) and the town's
  files are not in it.

## Rehearsal

Rehearsed on 2026-10-01 (dolt 2.3.2), recorded on bead gt-8z769.5:

- `TestIntegrationNightlyBackupRestores` runs the daemon's real backup path
  (`maintenanceBackup`, `CALL dolt_backup('sync-url', ...)`) against a private
  `dolt sql-server` on a temp data dir holding a committed row, an
  uncommitted row and a dolt_ignored `events` table, then `dolt backup
  restore` into a new dir, serves that copy on a free port and queries it:
  all three survive, history intact.
- Steps 1-2 above were run by hand against a scratch server: the restored
  copy served on a free port returned both rows, the ignored table and the
  full `dolt_log`.

Step 3 has not been run against the live town.
