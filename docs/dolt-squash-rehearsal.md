# Rehearsing the Dolt squash

`gt-squash-rehearse` runs the automated Dolt squash (`internal/doltsquash`) against a scratch copy restored from the nightly backup, never the live server, and records each step's timing and table hashes (gt-b1iwpa). Its logic is `internal/squashrehearsal`; run these steps on the Mac from the repository.

## 1. Pick the night and the image

Before restoring, read [the restore runbook](dolt-restore.md) for what makes a night complete; never use a `.partial` directory. A glob or "newest" picks a `-pre-` directory, or a night newer than the one wanted, so name `NIGHT` here. The nightlies under `$HOME/gt-backups/dolt` are kept about two weeks; copy a night needed for a diagnosis into `$ROOT/backup` before then, a step the overseer takes rather than this doc's commands.

Take `IMAGE` from the running server, not from the version pinned in `internal/templates`: the rehearsal must use the image that holds the data. The live `gt-dolt` runs on the `desktop-linux` context (`docker context ls` lists it beside three colima contexts), and a different context would inspect, start and remove in the wrong engine, so the block pins it and stops unless the container answers there. Each Bash call starts a new shell, so a variable set in one block is empty in the next: the blocks in steps 2 and 5 re-read `$ROOT/env` and stop at `no env` when it is missing.

```bash
NIGHT=2026-10-01 DB=gt TOKEN=rehearse1 PORT=13307   # TOKEN: 8 to 32 lowercase letters or digits
case "$NIGHT" in
  *.partial|*-pre-*) echo "refusing: NIGHT=$NIGHT is a partial or pre- night"; exit 1 ;;
  "") echo "refusing: NIGHT is empty"; exit 1 ;;
esac
export DOCKER_CONTEXT=desktop-linux
IMAGE=$(docker inspect --format '{{.Config.Image}}' gt-dolt) \
  || { echo "refusing: gt-dolt does not answer on $DOCKER_CONTEXT"; exit 1; }
[ -n "$IMAGE" ] || { echo "refusing: gt-dolt has no image on $DOCKER_CONTEXT"; exit 1; }
ROOT="$HOME/gt/.runtime/squash-rehearsal-$(date +%Y%m%d-%H%M%S)"
NAME="squash-rehearsal-$TOKEN"
mkdir -p "$ROOT/data" "$ROOT/backup"
cat > "$ROOT/env" <<EOF
export DOCKER_CONTEXT=$DOCKER_CONTEXT
NIGHT=$NIGHT
DB=$DB
TOKEN=$TOKEN
PORT=$PORT
ROOT=$ROOT
IMAGE=$IMAGE
NAME=$NAME
EOF
echo "$ROOT"
```

## 2. Restore into the scratch directory (touches nothing live)

Restore from a writable copy under `$ROOT`, never from the night: a read-only mount fails with "fslock new /backup/gt/LOCK: read-only file system", and `$ROOT` goes with the copy in step 5. The restore needs a commit author in a fresh container, so the config comes first.

```bash
ROOT="$HOME/gt/.runtime/squash-rehearsal-20261001-120000"   # the path step 1 printed
[ -d "$ROOT" ] && . "$ROOT/env" || { echo "no env"; exit 1; }
cp -R "$HOME/gt-backups/dolt/$NIGHT/$DB" "$ROOT/backup/$DB"
docker run --rm --memory 8g --memory-swap 8g -w /data -v "$ROOT/backup:/backup" -v "$ROOT/data:/data" --entrypoint sh "$IMAGE" -c \
  "dolt config --global --add user.name rehearsal && dolt config --global --add user.email rehearsal@gastown.local && dolt backup restore file:///backup/$DB $DB"
```

Both 2026-12-06 failures exited 0, so read the output for an error line rather than trusting the exit status; the restore of `gt` that day took 4 m 15 s and left 7.2 GiB on disk. It carries the same 8g cap as the served container because it runs on the engine shared with the live server.

## 3. Serve it on a port other than 3307

```bash
NAME="squash-rehearsal-$TOKEN"
docker run -d --name "$NAME" --memory 8g --memory-swap 8g \
  -p "127.0.0.1:$PORT:3306" -e DOLT_ROOT_HOST=% -v "$ROOT/data:/var/lib/dolt" "$IMAGE"
docker exec "$NAME" dolt sql -q "CREATE DATABASE squash_scratch_$TOKEN"
```

The `--token` value names the marker database `squash_scratch_<token>`, which is how the tool knows it reached the scratch server.

## 4. Run the rehearsal

```bash
BD=/absolute/path/to/bd   # before the first run, read "The bd check" below
BDWS="$ROOT/bd-workspace"
go build ./cmd/gt-squash-rehearse
./gt-squash-rehearse --addr "127.0.0.1:$PORT" --database "$DB" --token "$TOKEN" --record "$ROOT/record.json" \
  --bd "$BD" --bd-workspace "$BDWS"
```

`--keep-days` defaults to 7 and `--max-runtime` to 2h; the first interrupt or SIGTERM cancels. A clean run exits 0; a failed one exits 1, naming the record path and its error on stderr.

### The bd check

bd traffic runs before, once per tick during and once after the `squash` step, proving a write still lands and reads back while the squash renames main; it reaches only the scratch server (gt-b1iwpa). Choose both in step 4:

- `BD`: the absolute path of a real bd program built from, or copied at, the version the town's bd gateway runs. Not the Mac's `bd` on `PATH` when it forwards to the town: the rehearsal refuses any program whose own `SHOW DATABASES` lacks `squash_scratch_$TOKEN`. Record `"$BD" --version` on gt-b1iwpa.
- `BDWS`: a path that does not exist yet, under `~/gt/.runtime`. The tool creates it, refusing one that exists, with a `.beads` naming only the target; step 5 removes it with `$ROOT`.

The `squash` step's `result` records the check: `traffic.Writes` holds one entry per surviving round with `Round`, `ID`, `Marker`, `Started` and `Millis`; `traffic.During` counts the rounds that ran while the squash renamed main; `traffic.Failures` holds each failed call, with bd's output withheld; `lost` names each write whose marker `Verify` did not read back. The run is clean only with no failure, `During` above 0 and nothing `lost`. Copy the end line's `clean` value, the counts and any failure lines to gt-b1iwpa.

Unproven until the first run: that this bd opens the restored database (its schema migration gate and project id), and that its answers hold the JSON the tool parses (`data.ID`, `data[].Text`, the `SHOW DATABASES` rows). Not covered: a call that overlapped the rename instant exactly, long-lived sessions, and the town's bd gateway.

## Recording

Run these before step 5 removes the container. Stream stats for the whole of step 4, and read the database size before it starts and after it ends:

```bash
docker stats "$NAME" > "$ROOT/docker-stats.txt" &   # start before step 4, stop it after
docker exec "$NAME" du -sk "/var/lib/dolt/$DB"      # before step 4, and again after it
```

Then, once the tool has exited, read the cgroup peak and events and inspect the container:

```bash
docker exec "$NAME" cat /sys/fs/cgroup/memory.peak /sys/fs/cgroup/memory.events
docker inspect --format '{{.State.OOMKilled}} {{.RestartCount}}' "$NAME"
```

`memory.peak` is the peak since the container started and includes page cache, so it reads higher than the anonymous memory figures in [Dolt storage](design/dolt-storage.md); `oom_kill` in `memory.events` must be 0 and the inspected `OOMKilled` must be false. `memory.peak` is unproven in this engine.

The record file is one JSON line per fact; `kind` is `start`, `step` or `end`, and a `step` line's `data` names its step in `name` (`squash`, `after-swap`, `retain`, `gc`) with `millis`, `result` and an `error` on failure. The `squash` step's `result.squash` holds:

- `Before` and `Verified`: main's `Tip`, `Commits` and per-table `Rows` and `Hash` under `Tables`, read before the rebase and again at the verified tip.
- `Summary.Rebase`, `Summary.Catchup` and `Summary.Swap`: how long each phase took, in nanoseconds on the run's clock.

The `after-swap` step's `result` is that record after the swap, and the `gc` step's `result.record` is it after the gc. A killed run keeps the lines it wrote and can leave the database `squash_rehearsal_lock`; restore afresh for the next run.

## 5. Remove the container and the data

```bash
ROOT="$HOME/gt/.runtime/squash-rehearsal-20261001-120000"   # the path step 1 printed
[ -d "$ROOT" ] && . "$ROOT/env" || { echo "no env"; exit 1; }
docker rm -f "$NAME"
case "$ROOT" in "$HOME"/gt/.runtime/squash-rehearsal-*) rm -rf "$ROOT" ;; *) echo "refusing: ROOT=$ROOT" ;; esac
```

The `case` is the only path to `rm -rf`, so a `ROOT` outside `$HOME/gt/.runtime/squash-rehearsal-*` is refused instead of removed.

## What the tool refuses

- A positional argument; a target that is not a `127.0.0.1` or `::1` host with a digits-only port from 1 to 65535; port 3307; a database name outside letters, digits, `_` and `-`; a token outside 8 to 32 lowercase letters or digits; keep-days below 1; a max-runtime of 0 or less; a non-absolute record, bd or bd-workspace path. A refused line exits 2 before connecting and creates no record.
- A server whose `SHOW DATABASES` holds no `squash_scratch_<token>` database: the tool sends that one statement and closes the connection.
- A record path that exists or whose directory is missing; a second run on the same server, whose run marker `squash_rehearsal_lock` cannot be created; a run that held or whose swap conflicted; retention that kept the old branches; a gc with no after-swap record.
- A missing or empty `--bd` or `--bd-workspace`, a `--bd-workspace` that already exists, or a bd whose `SHOW DATABASES` lacks `squash_scratch_<token>`: the run writes an error end line and no step runs.

## What is unproven until the first run

That the image reads its data from `/var/lib/dolt`, and that root from the host reaches the server with `DOLT_ROOT_HOST=%`; the connection or the marker proof fails if either is wrong.
