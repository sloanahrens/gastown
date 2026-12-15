# Rehearsing the Dolt squash

`gt-squash-rehearse` runs the automated Dolt squash (`internal/doltsquash`) against a scratch copy restored from the nightly backup, never the live server, and records each step's timing and table hashes (gt-b1iwpa). Its logic is `internal/squashrehearsal`; run these steps on the Mac from the repository.

## 1. Pick the night and the image

Before restoring, read [the restore runbook](dolt-restore.md) for what makes a night complete; never use a `.partial` directory. A glob or "newest" picks a `-pre-` directory, or a night newer than the one wanted, so name `NIGHT` here. The nightlies under `$HOME/gt-backups/dolt` are kept about two weeks; copy a night needed for a diagnosis into `$ROOT/backup` before then, a step the overseer takes rather than this doc's commands.

Take `IMAGE` from the running server, not from the version pinned in `internal/templates`: the rehearsal must use the image that holds the data. The live `gt-dolt` runs on the `desktop-linux` context (`docker context ls` lists it beside three colima contexts), and a different context would inspect, start and remove in the wrong engine, so the block pins it and stops unless the container answers there. The block also takes one stamp, prints it, and derives `ROOT`, `TOKEN` and the env file from it, so every path and name belongs to this run alone.

Each Bash call starts a new shell, so a variable set in one block is empty in the next, and a typed path must never reach another run's file: every later block sets `STAMP` to the value step 1 printed and sources `$ENVF`, refusing a missing file or a stamp that does not match.

```bash
NIGHT=2026-10-01 DB=gt PORT=13307
case "$NIGHT" in
  *.partial|*-pre-*) echo "refusing: NIGHT=$NIGHT is a partial or pre- night"; exit 1 ;;
  "") echo "refusing: NIGHT is empty"; exit 1 ;;
esac
case "$NIGHT" in [0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]) ;; *) echo "refusing: NIGHT=$NIGHT is not YYYY-MM-DD"; exit 1 ;; esac
case "$DB" in ''|*[!A-Za-z0-9_-]*) echo "refusing: DB=$DB is not [A-Za-z0-9_-]+"; exit 1 ;; esac
case "$PORT" in ''|*[!0-9]*) echo "refusing: PORT=$PORT is not digits"; exit 1 ;; esac
export DOCKER_CONTEXT=desktop-linux
case "$DOCKER_CONTEXT" in desktop-linux) ;; *) echo "refusing: DOCKER_CONTEXT=$DOCKER_CONTEXT is not desktop-linux"; exit 1 ;; esac
IMAGE=$(docker inspect --format '{{.Config.Image}}' gt-dolt) \
  || { echo "refusing: gt-dolt does not answer on $DOCKER_CONTEXT"; exit 1; }
[ -n "$IMAGE" ] || { echo "refusing: gt-dolt has no image on $DOCKER_CONTEXT"; exit 1; }
case "$IMAGE" in ''|*[!A-Za-z0-9./:@_-]*) echo "refusing: IMAGE=$IMAGE is not [A-Za-z0-9./:@_-]+"; exit 1 ;; esac
STAMP=$(date +%Y%m%d%H%M%S)
case "$STAMP" in [0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]) ;; *) echo "refusing: STAMP=$STAMP is not 14 digits"; exit 1 ;; esac
echo "$STAMP"
ROOT="$HOME/gt/.runtime/squash-rehearsal-$STAMP"
TOKEN="t$STAMP"
ENVF="$ROOT/env"
NAME="squash-rehearsal-$TOKEN"
BDWS="$ROOT/bd-workspace"
case "$TOKEN" in ''|*[!A-Za-z0-9_-]*) echo "refusing: TOKEN=$TOKEN is not [A-Za-z0-9_-]+"; exit 1 ;; esac
case "$NAME" in ''|*[!A-Za-z0-9_-]*) echo "refusing: NAME=$NAME is not [A-Za-z0-9_-]+"; exit 1 ;; esac
mkdir -p "$ROOT/data" "$ROOT/backup"
printf 'export DOCKER_CONTEXT=%s\nNIGHT=%s\nDB=%s\nPORT=%s\nSTAMP=%s\nROOT=%s\nTOKEN=%s\nIMAGE=%s\nNAME=%s\nBDWS=%s\n' "$DOCKER_CONTEXT" "$NIGHT" "$DB" "$PORT" "$STAMP" "$ROOT" "$TOKEN" "$IMAGE" "$NAME" "$BDWS" > "$ENVF"
```

`$ENVF` holds the ten variables every later step sources; the file tool is the way to write a fixed file in a guarded shell, which refuses a here-document, and the block writes this file with one `printf` from the checked values.

## 2. Restore into the scratch directory (touches nothing live)

Restore from a writable copy under `$ROOT`, never from the night: a read-only mount fails with "fslock new /backup/gt/LOCK: read-only file system", and `$ROOT` goes with the copy in step 5. The restore needs a commit author in a fresh container, so the config comes first.

```bash
STAMP=20261001120000
ROOT="$HOME/gt/.runtime/squash-rehearsal-$STAMP"; ENVF="$ROOT/env"; WANT="$STAMP"
[ -n "$STAMP" ] && [ -f "$ENVF" ] || { echo "refusing: no env file for STAMP=[$STAMP]"; exit 1; }
. "$ENVF"
[ "$STAMP" = "$WANT" ] || { echo "refusing: env file is for another run"; exit 1; }
cp -R "$HOME/gt-backups/dolt/$NIGHT/$DB" "$ROOT/backup/$DB"
docker run --rm --memory 8g --memory-swap 8g -w /data -v "$ROOT/backup:/backup" -v "$ROOT/data:/data" --entrypoint sh "$IMAGE" -c \
  "dolt config --global --add user.name rehearsal && dolt config --global --add user.email rehearsal@gastown.local && dolt backup restore file:///backup/$DB $DB"
```

Both 2026-12-06 failures exited 0, so read the output for an error line rather than trusting the exit status; the restore of `gt` that day took 4 m 15 s and left 7.2 GiB on disk. It carries the same 8g cap as the served container because it runs on the engine shared with the live server.

## 3. Serve it on a port other than 3307

The scratch server starts from a copy of the live server's configuration file, not the image defaults. The live `gt-dolt` starts with `--config` on a managed file under `$HOME/gt/.runtime/dolt-container/`; the container's own command shows the path:

```bash
docker inspect --format '{{.Config.Cmd}}' gt-dolt
```

The block below copies that file to `$ROOT/config.yaml`, changes its `data_dir` to `/var/lib/dolt`, mounts the copy read-only and passes it with `--config`. The live file sets these, which the image defaults do not, so a timeout or a gc memory figure taken from the defaults would not be the live server's:

- read and write timeouts of 300000 ms;
- `auto_gc_behavior` on, with `archive_level: 0`;
- `dolt_stats_enabled: 0`.

The file's header says it holds no password, so the copy holds none either. The scratch server has no password (`DOLT_ROOT_HOST=%` and no root password) and is reachable only because the port is published as `127.0.0.1:$PORT`; never drop the `127.0.0.1` prefix from `-p`.

The image's entrypoint (`tini -- docker-entrypoint.sh`) adds `sql-server` itself, so the block passes only `--config` after `"$IMAGE"`: a second `sql-server` is a positional argument and Dolt exits with "sql-server does not take positional arguments" (gt-1d3kd9). The container still shows Up and `docker exec "$NAME" dolt sql` reads the data directory without a server, so neither proves the server serves. The block waits for `Ready for connections` in the container log before it creates the database, and prints the last 20 log lines and exits 1 when that line never comes.

```bash
STAMP=20261001120000
ROOT="$HOME/gt/.runtime/squash-rehearsal-$STAMP"; ENVF="$ROOT/env"; WANT="$STAMP"
[ -n "$STAMP" ] && [ -f "$ENVF" ] || { echo "refusing: no env file for STAMP=[$STAMP]"; exit 1; }
. "$ENVF"
[ "$STAMP" = "$WANT" ] || { echo "refusing: env file is for another run"; exit 1; }
CFG=$(docker inspect --format '{{.Config.Cmd}}' gt-dolt | tr -d '[]' | awk '{for (i = 1; i < NF; i++) if ($i == "--config") print $(i + 1)}')
case "$CFG" in "$HOME"/gt/.runtime/dolt-container/*) ;; *) echo "refusing: live --config [$CFG] is not under dolt-container"; exit 1 ;; esac
[ -f "$CFG" ] || { echo "refusing: no live config at [$CFG]"; exit 1; }
sed 's|^\( *data_dir:\).*|\1 /var/lib/dolt|' "$CFG" > "$ROOT/config.yaml"
grep -q '^ *data_dir: */var/lib/dolt *$' "$ROOT/config.yaml" || { echo "refusing: data_dir is not /var/lib/dolt in the copy"; exit 1; }
docker run -d --name "$NAME" --memory 8g --memory-swap 8g \
  -p "127.0.0.1:$PORT:3306" -e DOLT_ROOT_HOST=% \
  -v "$ROOT/data:/var/lib/dolt" -v "$ROOT/config.yaml:/etc/dolt/config.yaml:ro" \
  "$IMAGE" --config /etc/dolt/config.yaml
i=0
until docker logs "$NAME" 2>&1 | grep -q 'Ready for connections'; do
  i=$((i+1)); [ "$i" -ge 60 ] && { docker logs --tail 20 "$NAME" 2>&1; exit 1; }
  sleep 1
done
docker exec "$NAME" dolt sql -q "CREATE DATABASE squash_scratch_$TOKEN"
```

The `--token` value names the marker database `squash_scratch_<token>`, which is how the tool knows it reached the scratch server.

## 4. Run the rehearsal

```bash
STAMP=20261001120000
ROOT="$HOME/gt/.runtime/squash-rehearsal-$STAMP"; ENVF="$ROOT/env"; WANT="$STAMP"
[ -n "$STAMP" ] && [ -f "$ENVF" ] || { echo "refusing: no env file for STAMP=[$STAMP]"; exit 1; }
. "$ENVF"
[ "$STAMP" = "$WANT" ] || { echo "refusing: env file is for another run"; exit 1; }
BD=/absolute/path/to/bd   # before the first run, read "The bd check" below
echo "BD=$BD" >> "$ENVF"
go build ./cmd/gt-squash-rehearse
./gt-squash-rehearse --addr "127.0.0.1:$PORT" --database "$DB" --token "$TOKEN" --record "$ROOT/record.json" \
  --bd "$BD" --bd-workspace "$BDWS"
```

`--keep-days` defaults to 7 and `--max-runtime` to 2h; the first interrupt or SIGTERM cancels. A clean run exits 0; a failed one exits 1, naming the record path and its error on stderr.

### Retrying a failed run

A failed run is retried as a new run, never re-run in place. The tool refuses a second run on one server, since the run marker `squash_rehearsal_lock` stays in that restored database, and it refuses a `--bd-workspace` that exists. A retry therefore needs a new `TOKEN`, a new `BDWS` and a fresh restore:

- Run step 1 again with a new `STAMP`: it derives a new `ROOT`, `TOKEN`, `NAME` and `BDWS`.
- Run step 2 into the new `ROOT`, then step 3 for the new container, then step 4.
- The failed run's container publishes its `PORT` until step 5 removes it, so the retry takes a free port or waits for step 5. Step 5 also removes the failed run's record, so copy it to gt-b1iwpa first.

A refusal that names the lock or the existing workspace is what a re-run gets; it is not a tool bug.

### The bd check

bd traffic runs before, once per tick during and once after the `squash` step, proving a write still lands and reads back while the squash moves main in place; it reaches only the scratch server (gt-b1iwpa). Choose both in step 4:

- `BD`: the absolute path of a real bd program at the version the town's bd gateway runs. Build it from a worktree of a crew clone of the beads repository at the gateway's commit, or copy such a build. Never add that worktree in a rig's canonical mayor clone, the one the installer builds from: a worktree adds metadata to that clone's `.git`. Not the Mac's `bd` on `PATH` when it forwards to the town: the rehearsal refuses any program whose own `SHOW DATABASES` lacks `squash_scratch_$TOKEN`. Record `"$BD" --version` on gt-b1iwpa.
- `BDWS` (`$ROOT/bd-workspace` from the env file): a path that does not exist yet, under `$HOME/gt/.runtime`. The tool creates it, refusing one that exists, with a `.beads` naming only the target; step 5 removes it with `$ROOT`.

The `squash` step's `result` records the check: `traffic.Writes` holds one entry per surviving round with `Round`, `ID`, `Marker`, `Started` and `Millis`; `traffic.During` counts the rounds that ran while the squash moved main in place; `traffic.Failures` holds each failed call, with bd's output withheld; `lost` names each write whose marker `Verify` did not read back. The run is clean only with no failure, `During` above 0 and nothing `lost`. Copy the end line's `clean` value, the counts and any failure lines to gt-b1iwpa.

Unproven until the first run: that this bd opens the restored database (its schema migration gate and project id), and that its answers hold the JSON the tool parses (`data.ID`, `data[].Text`, the `SHOW DATABASES` rows). Not covered: a call that overlapped the reset instant exactly, long-lived sessions, and the town's bd gateway.

## Recording

Run these before step 5 removes the container. Record stats for the whole of step 4, and read the database size before it starts and after it ends. Also list the ignored tables (`SELECT table_name FROM dolt_ignore WHERE ignored = 1`), count the rows of each ignored table on `main` before step 4 and again after it, and after the run restart the scratch server and read `active_branch()`: a clean run loses no ignored row and answers `main`. The scratch server has no password and is reachable only through `127.0.0.1:$PORT`; these commands go through `docker`, so they need neither.

```bash
STAMP=20261001120000
ROOT="$HOME/gt/.runtime/squash-rehearsal-$STAMP"; ENVF="$ROOT/env"; WANT="$STAMP"
[ -n "$STAMP" ] && [ -f "$ENVF" ] || { echo "refusing: no env file for STAMP=[$STAMP]"; exit 1; }
. "$ENVF"
[ "$STAMP" = "$WANT" ] || { echo "refusing: env file is for another run"; exit 1; }
nohup sh -c 'i=0; while [ "$i" -lt 720 ]; do t=$(date +%T); docker stats --no-stream --format "{{.Name}} {{.MemUsage}} {{.CPUPerc}}" | sed "s/^/$t /"; i=$((i+1)); sleep 10; done >> "$1/docker-stats.txt"' sh "$ROOT" >/dev/null 2>&1 &   # start before step 4
echo $! > "$ROOT/stats.pid"
docker exec "$NAME" du -sk "/var/lib/dolt/$DB"      # before step 4, and again after it
docker exec "$NAME" dolt sql -q "USE $DB; SELECT table_name FROM dolt_ignore WHERE ignored = 1"   # before step 4
docker exec "$NAME" dolt sql -q "USE $DB; SELECT COUNT(*) FROM <ignored table>"                  # before and after step 4
docker restart "$NAME"   # after step 4; wait for "Ready for connections" in docker logs
docker exec "$NAME" dolt sql -q "USE $DB; SELECT active_branch()"                                 # a clean run answers main
```

The loop takes 720 samples 10 s apart, so it ends by itself after two hours; a longer rehearsal raises the one number 720 and never removes the bound. `timeout` is not used because it is not on a stock macOS host. `nohup` execs the shell, so `$!` is the pid of the one `sh` that holds the whole loop, and step 5 stops it from `$ROOT/stats.pid`.

The stop leaves nothing behind: the loop's `sh` has no trap, so a TERM ends it at once; each sample is `docker stats --no-stream`, which exits by itself after one reading, so the only things alive when the `sh` is killed are the one `docker stats | sed` of that second and one `sleep 10`, and both end on their own within seconds and write no further sample. A run that is never stopped ends by itself at the bound and leaves `$ROOT/stats.pid` naming a pid that no longer runs the loop; step 5 treats that as an ended recording and still removes the container.

The stats command takes no container name, so the file holds every running container, the live ones beside the scratch server; a peak can then be read against the load the town was under, since a measurement is taken under normal load and the load is recorded with it. A bare `docker stats > file` holds neither names nor times and repeats ANSI cursor codes from one line to the next: in the 2026-12-06 file a peak cannot be tied to its container or to the restore, the squash, the swap or the gc. `--no-stream` also avoids the cursor-control output of the streaming form.

Then, with the recording stopped and once the tool has exited, read the cgroup peak and events from the scratch container and inspect it:

```bash
docker exec "$NAME" cat /sys/fs/cgroup/memory.peak /sys/fs/cgroup/memory.events
docker inspect --format '{{.State.OOMKilled}} {{.RestartCount}}' "$NAME"
```

`memory.peak` is the peak since the container started and includes page cache, so it reads higher than the anonymous memory figures in [Dolt storage](design/dolt-storage.md); `oom_kill` in `memory.events` must be 0 and the inspected `OOMKilled` must be false. `memory.peak` is unproven in this engine.

The record file is one JSON line per fact; `kind` is `start`, `step` or `end`. The `start` line holds `address`, `database`, `keep_days`, `bd` and `bd_workspace`; the `end` line holds `clean` and an `error` on failure. A `step` line's `data` names its step in `name` (`squash`, `after-swap`, `retain`, `gc`) with `started`, `millis`, `result`, an `error` on failure, and `longest` when the step ran a statement: `statement` (its first 120 runes) and `millis`, the slowest statement since the previous step. A clean rehearsal needs every `longest.millis` under 60000. The `squash` step's `result.squash` holds:

- `Before` and `Verified`: main's `Tip`, `Commits` and per-table `Rows` and `Hash` under `Tables`, read before the squash and again at the last picked tip.
- `Squash`: `At` and `Squashed`, the cut commit and the commits it folded. `Catchup`: `Tip`, `Passes`, `Picks`, `Empty`, `Retries` and `Cleared`. `Verify`: `MainTip`, `Moved` and `Differences` (each with `Table`, `Commit`, `Kind`, `Want`, `Got`). `Swap`: `SwappedTip`, `OldTip`, `Tail`, `Replayed`, `Retries`, `Cleared`, `Conflict`, `RenamedBack` and `Reason`.
- `Recovered`: `State`, `From`, `Cut`, `Dropped`, `Kept`, `Landed`, `Unreplayed` and `Reason`; `Held`; and `Summary`: `CommitsBefore`, `CommitsAfter`, `AfterRead`, `Rebase`, `Catchup`, `Swap`, `Tail` and `Retries`. `Summary`'s three times are how long the squash, catch-up and swap took, in nanoseconds on the run's clock; `Summary.Rebase` still names the squash. `Catchup.Cleared` and `Swap.Cleared` count the foreign key violation records the picks cleared; an aborted pick keeps the counts of the picks before it.

The `after-swap` step's `result` is that record after the swap, the `retain` step's `result` is `RetainResult`, and the `gc` step's `result.record` is it after the gc. A killed run keeps the lines it wrote and can leave the database `squash_rehearsal_lock`; restore afresh for the next run. Each rehearsal starts from a fresh restore, so it does not exercise resume.

## 5. Remove the container and the data

```bash
STAMP=20261001120000
ROOT="$HOME/gt/.runtime/squash-rehearsal-$STAMP"; ENVF="$ROOT/env"; WANT="$STAMP"
[ -n "$STAMP" ] && [ -f "$ENVF" ] || { echo "refusing: no env file for STAMP=[$STAMP]"; exit 1; }
. "$ENVF"
[ "$STAMP" = "$WANT" ] || { echo "refusing: env file is for another run"; exit 1; }
BASE=$(cd "$HOME/gt/.runtime" && pwd -P) || { echo "refusing: no base"; exit 1; }
[ -n "$ROOT" ] && [ ! -L "$ROOT" ] || { echo "refusing: ROOT=[$ROOT] is empty or a symlink"; exit 1; }
R=$(cd "$ROOT" && pwd -P) || { echo "refusing: cannot resolve ROOT=[$ROOT]"; exit 1; }
case "$R" in "$BASE"/squash-rehearsal-*) ;; *) echo "refusing: $R is outside $BASE"; exit 1 ;; esac
case "${R#"$BASE"/}" in */*) echo "refusing: $R has more than one level"; exit 1 ;; esac
[ -f "$ROOT/stats.pid" ] || { echo "refusing: $ROOT/stats.pid is missing: the recording was not started in this run, or a stop already removed it"; exit 1; }
SP=$(cat "$ROOT/stats.pid")
if [ -n "$SP" ]; then
  case "$(ps -p "$SP" -o command=)" in
    *"docker stats"*) kill "$SP"
      i=0; while kill -0 "$SP" 2>/dev/null; do i=$((i+1)); [ "$i" -ge 20 ] && { echo "refusing: pid $SP did not end"; exit 1; }; sleep 0.5; done ;;
    *) echo "pid $SP is not the recording loop (the loop ended at its bound or the pid was reused); nothing was killed, and $ROOT/docker-stats.txt is complete to the bound" ;;
  esac
fi
rm -f "$ROOT/stats.pid"
docker rm -f "$NAME"
rm -rf "$R"
```

`cd ... && pwd -P` resolves every `..` and every symlink, so the checks read the resolved path (`realpath` is not assumed on the host); a `ROOT` that is itself a symlink is refused before it is resolved, and the second `case` refuses a resolved path with a further slash under the base. The `rm` takes the resolved `$R`, never `$ROOT`.

The pid file reads four ways. Missing, it refuses: the recording was never started in this run, or a stop already removed it. Empty, it means no recording was wanted; a reader who wants none runs `: > "$ROOT/stats.pid"` once before this step, and the block goes on without stopping anything. Holding the loop's pid, whose command shows `docker stats`, the block kills it and waits up to ten seconds, refusing a pid that does not end. Holding any other pid, the loop ended at its bound or the number was reused: the block says so, removes the file and goes on, and it never kills a pid whose command does not show `docker stats`.

## What the tool refuses

- A positional argument; a target that is not a `127.0.0.1` or `::1` host with a digits-only port from 1 to 65535; port 3307; a database name outside letters, digits, `_` and `-`; a token outside 8 to 32 lowercase letters or digits; keep-days below 1; a max-runtime of 0 or less; a non-absolute record, bd or bd-workspace path. A refused line exits 2 before connecting and creates no record.
- A server whose `SHOW DATABASES` holds no `squash_scratch_<token>` database: the tool sends that one statement and closes the connection.
- A record path that exists or whose directory is missing; a second run on the same server, whose run marker `squash_rehearsal_lock` cannot be created; a run that held or whose swap conflicted; retention that kept the old branches; a gc with no after-swap record.
- A missing or empty `--bd` or `--bd-workspace`, a `--bd-workspace` that already exists, or a bd whose `SHOW DATABASES` lacks `squash_scratch_<token>`: the run writes an error end line and no step runs.

## What is unproven until the first run

That the image reads its data from `/var/lib/dolt`, and that root from the host reaches the server with `DOLT_ROOT_HOST=%`; the connection or the marker proof fails if either is wrong. Also that the copied live config listens on the address and port the publish `127.0.0.1:$PORT:3306` reaches.

The Recording items are proven only by a run: whether the 10 s interval and the file size over a rehearsal's length are acceptable; whether `docker stats --no-stream --format` still writes any escape code (if the file carries them, `sed 's/\x1b\[[0-9;]*[A-Za-z]//g' "$ROOT/docker-stats.txt"` is the cleaner read); and that `ps -p ... -o command=` shows `docker stats` for the loop's `sh` on the host. The first real rehearsal records the answers.
