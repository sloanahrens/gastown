> Status: current (2026-12-30). Describes the town's Dolt server as it runs now: the `gt-dolt` container on the Mac, with the cutover finished. The page has no cutover or rollback procedure; it covers pausing, stopping, starting and recovering the container.

# The town's Dolt server in a Docker container

The container runs the same `dolt sql-server` on the same `.dolt-data`, under a
memory cap, with its port published on `127.0.0.1` only.

gt never creates the container. `gt dolt container plan` prints one `docker
create` command, and the operator reads, reviews and runs it. Once
`dolt.external_container` names the container in the pod's town root config
(see `mayor/town.json`), `gt dolt start`, `gt dolt stop` and `gt dolt restart`
run `docker start` and `docker stop` on it, but only where gt has a docker
socket. In this town gt has none: every `gt dolt` call from the Mac runs in the
daemon pod, which cannot reach the container, so stop and start the container
on the Mac with `docker stop gt-dolt` and `docker start gt-dolt`. The entry is
described under "A Dolt server in a Docker container" in [Dolt
storage](../design/dolt-storage.md).

Before any rewrite of the database, read "Before any rewrite" in [Dolt history
rewrites: offline procedures](../dolt-history-offline.md). Before any stop or
restart of the server, drain it: the three readings are polecats in the
`working` state, the landing queue and Dolt maintenance, and step 3 under
"Pausing, stopping, starting and recovering the container" gives each one's
command and what it must read.

## Pausing, stopping, starting and recovering the container

When the server is already down, run `gt dolt dump` first to keep the evidence.
Then skip step 3: there is nothing to drain and the readings cannot be taken.
Set the holds in steps 1 and 2, and go to step 4, whose drain condition does
not apply on this path.

1. Dispatch hold. Only the overseer sets the dispatch hold, the file
   `seat-refill.hold` in the pod's town root: any other reader asks the
   overseer to set it and waits. Check: `gt status` shows the `dispatch` row
   with the value `held`
   (the health report refreshes on its own schedule, so read again until it
   does).
2. Roll hold. The dispatch hold does not stop a roll, so run `gt update hold
   --reason "Dolt maintenance"`. Check: it prints `roll hold set by <owner>:
   Dolt maintenance`. Then confirm no update Job runs: `kubectl -n gt get jobs -l
   app.kubernetes.io/name=gt-update` shows no active Job, and `gt update status`
   prints the `roll hold:` line, as [the update guide](gt-update.md#holding-rolls-for-a-sitting) says.
3. Drain. Read all three. A reading that cannot be taken is not zero: wait and
   read again. Check: each bullet below reads as stated.
   - Polecats: `gt polecat list --all --json | jq '[.[] | select(.state=="working")] | length'` prints `0`.
   - Landings: every `landing/<rig>` row in `gt status` has the value `0 pending`. A row with work reads `<n> pending, oldest <age>`. Do not set a landing hold first: the queue would never empty.
   - Maintenance: `gt dolt status` shows no line `Dolt paused by ...`. Then read `gt town read daemon-log --match 'squash: ' --tail 60`. No squash run is in flight unless one of these two holds:
     - the newest line starting `squash: due — ` has no later `squash: ` line: a check has started and has not reported;
     - a database has a line `squash: <db>: due: <what tripped> over the limit, cut <time> (<readings>)` with no later line for that database containing one of: `the run finished`, `the run held`, `the run failed`, `the run waits`, `holding: the last backup`, `skipping this check`, `the run did not start`, `the deferral is not stamped`.

   In either case wait and read again. If the ending line has not appeared after an hour (a daemon restart can cut a run off), ask the overseer before going on. Any other line, `no threshold tripped` among them, means no run for that database.
4. Pause, only once the drain of step 3 reads zero, or at once when the server was already down and step 3 was skipped: `gt dolt pause --reason 'Dolt container maintenance' --until 1h`. It writes the pause marker, `daemon/dolt.pause` in the pod's town root, and `gt dolt start` refuses while the pause holds. Check: `gt dolt pause` prints `Dolt paused by <actor> until <time>: Dolt container maintenance`, and `gt dolt status` shows the same line.
5. Stop, on the Mac: `docker stop gt-dolt`. Check: `docker inspect -f '{{.State.Running}}' gt-dolt` prints `false`.
6. Do the work. To recover data, follow [Restoring a Dolt database from the
   nightly backup](../dolt-restore.md). It defines a night, a `.partial`
   directory and what `dolt backup restore` does, and it pauses Dolt before it
   restores. Check: follow that guide to its end before step 7.
7. Start, on the Mac: `docker start gt-dolt`. Check: `docker exec -w
   "$HOME/gt/.dolt-data" gt-dolt dolt sql -q 'SELECT 1'` exits 0 and prints a
   one-row table holding `1` (no password is needed from inside the data
   directory). Repeat until it does. If it does not after a few minutes, read
   `docker logs gt-dolt` and leave the pause and holds in place.
8. Unpause: `gt dolt unpause`. Check: it prints `Dolt pause lifted`, and `gt dolt
   status` shows `Dolt server is running (container gt-dolt)` with no `Dolt
   paused by` line.
9. Release: `gt update release`. Check: it prints `roll hold released`. Then the
   overseer lifts the dispatch hold. Check: `gt status` no longer shows
   `dispatch` as `held`.

## Accounts

The server has four accounts, each reachable from any host (`@'%'`):

- `root@%`: has a password, and no client connects as root.
- `gtdaemon@%`: the daemon, the dashboard and `gt dolt`, through
  `operational.dolt`.
- `bdgw@%`: the bd gateway, through its Secret, granted per database.
- `bdgwsql@%`: the bd gateway's sql verb, through its own Secret, granted
  SELECT on each rig database the sql verb serves and nothing else.

Password files are mode 0600 in `~/.config/gt/dolt/` and are never printed.
`gt dolt users` reports whether each password is set, never the password.

Onboarding a rig creates the rig's database and adds the gateway's access to
it; an account that may grant runs:

```sql
GRANT SELECT,INSERT,UPDATE,DELETE,CREATE,ALTER,DROP,INDEX,REFERENCES,EXECUTE ON `<db>`.* TO 'bdgw'@'%';
```

`bdgw` cannot create the database itself, so the database exists before the
grant. The sql account needs its own SELECT on the new database,
``GRANT SELECT ON `<db>`.* TO 'bdgwsql'@'%'``, or sql calls for that rig are
refused by Dolt with an access error.

The sql account is `bdgwsql@%`, the account the gateway's sql verb connects as.
An account that may grant creates it with `CREATE USER 'bdgwsql'@'%' IDENTIFIED
BY '<password>'` and then runs ``GRANT SELECT ON `<db>`.* TO 'bdgwsql'@'%'`` once
for each rig database the sql verb serves, with the database name in backticks:
`hq`, `be`, `gt`, `om`, `hm`, `mango`, `devops`, `fractals`, `beaver`,
`agentlab`, `toolbox` and `claude`. Those SELECT grants are all the account
holds. Its password is a mode 0600 file in
`~/.config/gt/dolt/` and is never printed. The credential file the gateway reads
holds two lines, `user=bdgwsql` and `password=<password>`, and the render's
Secret carries that file as its `credentials` key. `bd sql` runs with
`--readonly`, so bd attempts no schema migration and no auto-commit on this
account; bd's strict `--readonly` flag is what skips them. `gt dolt users
--check` fails when `bdgwsql@%` exists and holds more than SELECT, naming the
account and the offending grant lines. It passes when the account is absent or
holds SELECT only. `gt dolt users --check` also fails when `bdgwsql@%` is listed
and its `SHOW GRANTS` returns no rows, since no grant line is not a SELECT-only
grant. To see the grants yourself, run `SHOW GRANTS FOR 'bdgwsql'@'%'` by hand
and confirm it lists only SELECT grants, one per database named above, and no
`*.*` line other than USAGE. `gt dolt users --check` also fails when a served
database has no SELECT grant for `bdgwsql@%`, and it names each such database.

## The database containers

Four database containers run in Docker Desktop, because they must survive everything else. `gt-dolt` is the Dolt server that holds every bead. `forgejo-db-1` is the Postgres that holds Forgejo's data. `hm-postgres` is the Postgres with the pgvector extension that holds history-man's index. `tracker-tracker-db-1` is the Postgres for the tracker, defined in `deploy/tracker/docker-compose.yml`. The bd gateway is not among them: it runs in the control cluster.

`gt dolt start`, `stop` and `status` with `--compose-unit` operate the Dolt compose unit. That unit holds Dolt alone. The running `gt-dolt` was created with `docker create`, not compose: it carries no compose labels (read 2026-12-30), so compose does not manage it. Before changing its compose file or its host mounts, read the header of `deploy/data/docker-compose.yml`.

## Recording gt-dolt's memory and CPU

Nothing recorded the container's memory or CPU before the 2026-11-24 21:37
outage: the daemon pod's resource sampler reads `ps` inside the pod, and its
`dolt` rows are the SQL client processes, not the container. The launchd job
`com.gastown.dolt-stats` runs `gt-dolt-stats` every 60 seconds, and the command
appends one row for the container to
`~/gt/.runtime/metrics/resources/<UTC date>.jsonl`. Installing it is an
overseer step (gt-ab5hpm), not a seat's: the Mac has `plutil` and `launchctl`,
and a seat has neither.

The template is `deploy/launchd/com.gastown.dolt-stats.plist` in the gastown
checkout; `/Users/__USER__` in it is the installing user's home, replaced when
the `sed` line copies it to `~/Library/LaunchAgents/`. Run the steps below
from that checkout, in one shell, where `&&` stops the chain at the first
failure: a failed build, `mkdir`, copy or `plutil -lint` never reaches the
bootstrap.

```bash
go build -o ~/.local/bin/gt-dolt-stats ./cmd/gt-dolt-stats &&
mkdir -p ~/gt/.runtime/metrics &&
sed "s|/Users/__USER__|$HOME|g" deploy/launchd/com.gastown.dolt-stats.plist \
  > ~/Library/LaunchAgents/com.gastown.dolt-stats.plist &&
plutil -lint ~/Library/LaunchAgents/com.gastown.dolt-stats.plist &&
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.gastown.dolt-stats.plist
```

`gt-dolt-stats` imports no Dolt, so the bare build needs none of the ICU flags
the Makefile sets for Dolt's `go-icu-regex`. `mkdir -p ~/gt/.runtime/metrics`
comes before the bootstrap because launchd opens the job's stdout and stderr
paths before the command runs and does not create their parent directory.
`plutil -lint` checks the installed copy, the file launchd reads. The bootstrap
loads the job into the user's own GUI domain, `gui/$(id -u)`, so it needs no
sudo and no password, as for the other `com.gastown.*` agents.

A failing run of the loaded job writes one line,
`gt-dolt-stats: <step>: <error>` with the step `home`, `read`, `parse` or
`append`, to `~/gt/.runtime/metrics/dolt-stats.err`.

To read a row, take the newest one from the day file, or the container's newest
row by its `dolt-server` component:

```bash
tail -1 ~/gt/.runtime/metrics/resources/$(date -u +%F).jsonl | jq
jq -c 'select(.component == "dolt-server")' ~/gt/.runtime/metrics/resources/$(date -u +%F).jsonl | tail -1
```
