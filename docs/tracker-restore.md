# Restoring the tracker database from a nightly dump

> Status: current

`colima ssh --profile gt-control -- test -d "$HOME/gt-backups/tracker"` must
exit 0: the control VM must see the directory, and the overseer runs this check
before the apply. The profile name `gt-control` is read from the kube context
`colima-gt-control`, not run by this page.

Make the directory on the Mac with `mkdir -p "$HOME/gt-backups/tracker"`, check
it with the line above, and pass the same string to the render as
`--tracker-backup-host-path "$HOME/gt-backups/tracker"`. The three must be the
same string: the dump pod mounts the directory the flag names, and the control
VM sees it only at the path the check uses.

The Mac job's dumps in `~/gt-backups/tracker` are the ones to restore from.
The nightly `trackerbackup` run that writes one `pg_dump` of the tracker
database into the `tracker-backup` claim in the control cluster (gt-p85pw.48)
is the second source.

Before the night you need it, run step 2 once: a dump nobody has restored is a
hope, not a backup.

## What is on disk

The Mac launchd job `com.gastown.mac-watch-dump-tracker` runs `gt-mac-watch
dump-tracker` at 02:45 and writes `~/gt-backups/tracker/<UTC date>.dump` from a
`pg_dump` of the container `tracker-tracker-db-1`. It publishes a dump only
when the archive listing holds the tracker's tables, and keeps only the newest
dated dumps. The hourly job `com.gastown.mac-watch-spool-tracker` packs the
newest dump for the off-site copy. Restore from these dumps first.

The `tracker-backup` CronJob in namespace `gt` runs `trackerbackup` nightly, and
the job's pod mounts the `tracker-backup` claim at `/backups`. The job keeps the
newest fourteen dumps. With a host directory, the render takes the flag
`--tracker-backup-host-path "$HOME/gt-backups/tracker"`, and the dump pod
mounts that host directory at `/backups` instead of the claim, so the dumps are
written straight into that host directory and no reader Pod is needed; steps 1
and 2 read them there. Without the flag, the copy-out below places a CronJob
dump in `"$HOME/gt-backups/tracker"`; the Mac job writes its own there nightly.

```
/backups/ (the tracker-backup claim)
  2026-10-28.dump           complete: pg_dump exited 0 with a non-empty file
  2026-10-29.dump.partial   a run in progress, or a run that was killed
```

A `.dump` file is one PostgreSQL custom-format archive of the whole `tracker`
database. The runner publishes a night by renaming `<date>.dump.partial` to
`<date>.dump`, so a name that still ends in `.partial` is never restorable.

A job's pod mounts the claim for its run and exits when the run ends, so
between nights nothing is running to copy from. Without
`--tracker-backup-host-path`, the render writes a reader Pod for that,
`15-pod-tracker-backup-reader.yaml`, beside the CronJob. It mounts the claim
read-only at `/backups` on the image `--tracker-backup-image` names, and it is
never restarted. The render does not apply it. The reader runs `sleep` and the
copy below runs `cat`, both inside that image, so the image must carry both; the
render does not inspect an image's contents.
Apply it only to copy a dump out, from the `--out` directory of the render:

```bash
kubectl --context colima-gt-control -n gt apply -f 15-pod-tracker-backup-reader.yaml
kubectl --context colima-gt-control -n gt exec tracker-backup-reader -- ls /backups
kubectl --context colima-gt-control -n gt exec tracker-backup-reader -- cat /backups/2026-10-28.dump > ~/gt-backups/tracker/2026-10-28.dump
kubectl --context colima-gt-control -n gt delete -f 15-pod-tracker-backup-reader.yaml
```

Run the `exec` lines once the Pod is Running. Copy only a name that ends in
`.dump`: a `.partial` file is never restorable. The copy uses `exec cat`, not
`kubectl cp`, because `kubectl cp` needs `tar` in the image and `cat` needs
nothing. The claim is `ReadWriteOnce`, so delete the reader before the next
nightly run; a reader that still holds the claim can keep that run from
starting.

## 1. Pick a dump

```bash
ls -l ~/gt-backups/tracker/
```

Take the newest `.dump` from before the damage.

## 2. Restore into a scratch database and check it

```bash
cd tracker
TRACKER_DSN='postgres://tracker@127.0.0.1:5432/postgres?sslmode=disable' \
  go run ./cmd/trackerrestorecheck -dump ~/gt-backups/tracker/2026-10-28.dump
```

The command creates a scratch database on the cluster the DSN names, restores
the dump with `pg_restore --exit-on-error --no-owner`, reads a count, one list
page and one issue by id (`tracker/internal/restorecheck/subset.go`), and drops
the scratch database whatever happens, so it touches nothing live. It exits 0
only when the copy read back, and a failure names the step. The DSN's role must
be allowed to create and drop databases. Its password comes from `PGPASSWORD`
(the value in `tracker-db.env`) or a `0600` `~/.pgpass` entry for
`127.0.0.1:5432`, and the command never prints it.

These are the settings `deploy/tracker/docker-compose.yml` publishes for the
tracker database: port 5432 and role `tracker`, with the database swapped to
`postgres` for the connection that creates another one. The password the compose
file needs lives in `tracker-db.env` beside it. trackerd reaches the same
database through the `TRACKER_DSN` Secret of its Deployment; no plist holds
these settings, so a database elsewhere is named by that Secret.

The compose file also carries a one-shot `tracker-db-ensure` service for that
create connection. A fresh data directory can come up without the `tracker`
database: its first init's temporary server fails on the bind mount ("data
directory has wrong ownership"), so the entrypoint never runs the `POSTGRES_DB`
creation. Once `tracker-db` is healthy, the service creates `tracker` owned by
`tracker` when it is missing, prints what it did, and exits; a start with the
database already present changes nothing.

`--exit-on-error` stops at the first error, so a restore that would otherwise
have ignored one fails here. `--no-owner` gives the restored objects to your
role, which need not be the role the dump names as their owner.

To run the package check's own tests, from the repository root:

```bash
cd tracker && go test -tags integration ./internal/restorecheck/
```

It builds its own cluster and dump and needs no town.

## 3. Replace the live database (operator only)

Everything written since the dump is lost. The overseer owns this window: it
tells every live bird not to write `al-` beads until the lift, opens the window
by setting both holds, and closes it after the lift, when it tells them which
writes were lost.

The holds are files in the daemon pod; the Mac's copies under `~/gt` are read
by nothing. `seat-refill.hold` stops new work and `landing.hold` stops a new
landing pass; neither signals a running session. Set both with:

```bash
K="kubectl --kubeconfig ~/gt/.runtime/overseer/deployer-ops-current/gt-deployer-ops.kubeconfig --context gt-deployer-ops -n gt"
$K exec deploy/daemon -c daemon -- sh -c 'printf "%s\n" "overseer: tracker restore; drain and hold" > /Users/sloan/gt/seat-refill.hold'
$K exec deploy/daemon -c daemon -- sh -c 'printf "%s\n" "overseer: tracker restore; drain and hold" > /Users/sloan/gt/landing.hold'
```

Then wait for the drain, each reading to be zero; an unreadable reading is not
zero, as [the dolt container guide](guides/dolt-container.md) says at its top.
agentlab is the only tracker-routed rig: `gt polecat list agentlab --json` shows
no seat `working`, and the landing queue in `gt status` is empty.

Each line below must pass before the next one runs, and the dump has to read
back before anything is renamed: `pg_restore -l` lists an archive's contents
and fails on a file that is not a usable dump.

```bash
set -euo pipefail
if [ -z "${PGPASSWORD:-}" ] && [ ! -r "$HOME/.pgpass" ]; then
  echo "set PGPASSWORD from deploy/tracker/tracker-db.env, or add a ~/.pgpass entry for 127.0.0.1:5432" >&2
  false
fi
DUMP=~/gt-backups/tracker/2026-10-28.dump
MAINT="postgres://tracker@127.0.0.1:5432/postgres?sslmode=disable"
ASIDE="tracker_damaged_$(date +%Y%m%d%H%M%S)"

# 1. The dump must be readable before anything else moves.
pg_restore -l "$DUMP" > /dev/null

# 2. Nothing may hold the live database while it is renamed.
kubectl --context colima-gt-control -n gt scale deploy/trackerd --replicas=0

# 3. Keep the damaged copy under another name. Never delete it in place.
psql "$MAINT" -c "ALTER DATABASE tracker RENAME TO $ASIDE"

# 4. Restore the night into a fresh database under the name trackerd expects.
createdb --maintenance-db "$MAINT" tracker
pg_restore --exit-on-error --no-owner -d "postgres://tracker@127.0.0.1:5432/tracker?sslmode=disable" "$DUMP"

# 5. Read it back yourself before the service does.
psql "postgres://tracker@127.0.0.1:5432/tracker?sslmode=disable" -c "SELECT count(*) FROM tracker.issues WHERE NOT ephemeral"

# 6. Bring the service back.
kubectl --context colima-gt-control -n gt scale deploy/trackerd --replicas=1
```

A line that fails stops the block there: a dump that does not list (1) never
reaches the rename, and a restore that fails (4) keeps trackerd down rather
than serving a half-filled database. When a step after (2) fails, fix it and
run (6) by hand.

Stop between lines 5 and 6, before `trackerd` scales back up. Nothing is
deleted: line 3 renames the live database to `$ASIDE`. Read the restored
database's last sequence number, then list the lost writes from `$ASIDE` only
(new events there reuse those numbers):

```bash
psql "postgres://tracker@127.0.0.1:5432/tracker?sslmode=disable" -c "SELECT coalesce(max(seq),0) FROM tracker.events"
psql "postgres://tracker@127.0.0.1:5432/$ASIDE?sslmode=disable" -c "SELECT seq, ts, op, issue_id, actor FROM tracker.events WHERE seq > <that number> ORDER BY seq"
```

If the damaged copy cannot answer, record that the losses could not be listed.

Reconcile before the lift: a bead closed after the dump is open again, and the
dispatcher would sling its landed work a second time, so close it again from
the list. An issue's revision also returns to the dumped value.

Before the lift, both read-backs must answer: `$K exec deploy/daemon -c daemon
-- sh -c 'curl -s "$TRACKER_URL/readyz"'` returns ready, and `bd show` of an
agentlab bead from `~/gt/agentlab` answers. Then remove the two holds with the
same exec form, only when each file carries this window's note:

```bash
$K exec deploy/daemon -c daemon -- sh -c 'rm /Users/sloan/gt/seat-refill.hold'
$K exec deploy/daemon -c daemon -- sh -c 'rm /Users/sloan/gt/landing.hold'
```

A check that fails leaves both holds in place.

The renamed copy stays on the cluster until the restored database has served
for a while. Drop it then:

```bash
if [ -z "${PGPASSWORD:-}" ] && [ ! -r "$HOME/.pgpass" ]; then
  echo "set PGPASSWORD from deploy/tracker/tracker-db.env, or add a ~/.pgpass entry for 127.0.0.1:5432" >&2
  exit 1
fi
dropdb --maintenance-db "postgres://tracker@127.0.0.1:5432/postgres?sslmode=disable" --force "$ASIDE"
```

## Rehearsal

Rehearsed on 2026-10-29 (PostgreSQL 17.11, `/usr/lib/postgresql/17/bin`),
recorded on bead gt-p85pw.72. The temporary cluster was created for the run
with `initdb`, the tracker schema applied with `trackerd -migrate`, and three
issues seeded: an open task and an open bug, plus a closed agent bead so the
default list filter had something to leave out. The dump was taken with
`pg_dump -Fc`.

- Step 2: the block ran as written, DSNs pointing at the temporary cluster
  (its role was `postgres@`, so they carried no user). `--exit-on-error
  --no-owner` restored, the count printed `3`, the list printed `gt-def` then
  `gt-abc`, and the by-id read of `gt-def` printed `another one | open`, the
  title and status the list showed. The trap dropped the scratch database:
  `pg_database` held only `postgres` and `tracker` afterwards.
- Step 3, the database half: `pg_restore -l` exited 0, the rename to
  `tracker_damaged_...` succeeded, the fresh `tracker` restored and the count
  read `3` back. The two service lines (2 and 6) did not run: the rehearsal had
  no tracker service to stop or start.
- The package check: `go test ./internal/restorecheck/` (unit, the order and
  every refusal) and `go test -tags integration ./internal/restorecheck/`
  (a real `pg_dump` restored into a scratch database, the subset passing, and
  an empty dump refused with its copy dropped) both pass.
