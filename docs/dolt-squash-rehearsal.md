# Rehearsing the Dolt squash

`gt-squash-rehearse` runs the automated Dolt squash (`internal/doltsquash`) against a scratch copy restored from the nightly backup, never the live server, and records each step's timing and table hashes (gt-b1iwpa). Its logic is `internal/squashrehearsal`; run these steps on the Mac from the repository.

## 1. Pick the night and the image

Before restoring, read [the restore runbook](dolt-restore.md) for what makes a night complete; never use a `.partial` directory. Take `IMAGE` from the running server, not from the version pinned in `internal/templates`: the rehearsal must use the image that holds the data.

```bash
NIGHT=2026-10-01 DB=gt TOKEN=rehearse1 PORT=13307   # TOKEN: 8 to 32 lowercase letters or digits
ROOT="$HOME/gt/.runtime/squash-rehearsal-$(date +%Y%m%d-%H%M%S)"
IMAGE=$(docker inspect --format '{{.Config.Image}}' gt-dolt)
mkdir -p "$ROOT/data"
```

## 2. Restore into the scratch directory (touches nothing live)

```bash
docker run --rm -w /data -v "$HOME/gt-backups/dolt/$NIGHT:/backup:ro" -v "$ROOT/data:/data" \
  --entrypoint dolt "$IMAGE" backup restore "file:///backup/$DB" "$DB"
```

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
go build ./cmd/gt-squash-rehearse
./gt-squash-rehearse --addr "127.0.0.1:$PORT" --database "$DB" --token "$TOKEN" --record "$ROOT/record.json"
```

`--keep-days` defaults to 7 and `--max-runtime` to 2h; the first interrupt or SIGTERM cancels. A clean run exits 0; a failed one exits 1, naming the record path and its error on stderr.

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

The record file is one JSON line per fact; `kind` is `start`, `step` or `end`, and a `step` line's `data` names its step in `name` (`squash`, `after-swap`, `retain`, `gc`) with `millis`, `result` and an `error` on failure. The `squash` step's `result` holds:

- `Before` and `Verified`: main's `Tip`, `Commits` and per-table `Rows` and `Hash` under `Tables`, read before the rebase and again at the verified tip.
- `Summary.Rebase`, `Summary.Catchup` and `Summary.Swap`: how long each phase took, in nanoseconds on the run's clock.

The `after-swap` step's `result` is that record after the swap, and the `gc` step's `result.record` is it after the gc. A killed run keeps the lines it wrote and can leave the database `squash_rehearsal_lock`; restore afresh for the next run.

## 5. Remove the container and the data

```bash
docker rm -f "$NAME"
rm -rf "$ROOT"
```

## What the tool refuses

- A positional argument; a target that is not a `127.0.0.1` or `::1` host with a digits-only port from 1 to 65535; port 3307; a database name outside letters, digits, `_` and `-`; a token outside 8 to 32 lowercase letters or digits; keep-days below 1; a max-runtime of 0 or less; a non-absolute record, bd or bd-workspace path. A refused line exits 2 before connecting and creates no record.
- A server whose `SHOW DATABASES` holds no `squash_scratch_<token>` database: the tool sends that one statement and closes the connection.
- A record path that exists or whose directory is missing; a second run on the same server, whose run marker `squash_rehearsal_lock` cannot be created; a run that held or whose swap conflicted; retention that kept the old branches; a gc with no after-swap record.
- It drives no bd traffic: `--bd` and `--bd-workspace` are parsed, and no step starts bd.

## What is unproven until the first run

That the image reads its data from `/var/lib/dolt`, and that root from the host reaches the server with `DOLT_ROOT_HOST=%`; the connection or the marker proof fails if either is wrong.
