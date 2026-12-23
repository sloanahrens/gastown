# Recording the bd shim goldens

The bd shim's goldens in `cmd/bdshim/testdata/golden` are recorded from real bd by
`cmd/bdshim-record`. This runbook is the set of steps the overseer follows to re-record a row.
Placeholders: `$REPO` is the checkout, `$RUN` is the recorder's working directory.

1. **Check, then record, the whole table.** The recorder runs `Capture(Table())` and cannot record one
   row. Run it with `-check` first: it writes nothing and lists the goldens that differ. Then run it
   without `-check`, and `git status` in `$REPO` shows only the rows that changed.
   *Why:* a row cannot be recorded alone, and `-check` shows the blast radius before any file is written.

2. **Build the bd image.** The container's bd must be the host's bd on PATH in release, build id,
   commit and schema level (`bd version` must match). A checkout's branch stamp is ignored. The
   guard refuses a mismatch before it writes anything. Build a linux/arm64 bd from the bd commit,
   stamped `-X main.Build=<the build id the host's bd version prints, character for character>
   -X main.Commit=<full commit>`. Put it at `bin/bd` in `$RUN/image`, beside a two-line Dockerfile:

   ```
   FROM gastown-polecat:dev
   COPY bin/bd /usr/local/bin/bd
   ```

   Build and tag it `bdshim-rec:<first 8 characters of the bd commit>`, for example
   `docker build -t bdshim-rec:<tag> $RUN/image`.
   *Why:* the polecat image's bd prints build id `dev` or another stamp, so the thin image swaps in a
   bd that matches the host.

   **Source.** The host's bd on PATH is built from the beads fork's `main`, the Forgejo repository
   `beads` of the town's operator account. On 12-22 the host's `bd version` printed
   `bd version 1.2.2 (b8dafad: b8dafad4e427) schema<=67`, and `git ls-remote` on the fork showed
   `b8dafad4e4278da76826fd521e936d2c95eec1d2` at `HEAD` and `refs/heads/main`. When a recording is
   planned, take the commit the host's `bd version` line prints, never a fixed one. A beads checkout
   that has not fetched that commit cannot build it. The overseer fetches in a clone of their own,
   never in another session's clone.

   **Build line.** The fork's Makefile sets `GIT_BUILD := $(shell git rev-parse --short HEAD)`,
   `GIT_COMMIT := $(shell git rev-parse HEAD)`, `BUILD_TAGS := gms_pure_go` and `export CGO_ENABLED := 1`,
   and builds bd with `go build -tags "gms_pure_go" -ldflags="-X main.Build=$(GIT_BUILD) -X main.Commit=$(GIT_COMMIT)" -o <dir>/bd ./cmd/bd`.
   The recording bd is that command run for linux/arm64 at the host's commit:

   ```
   GOOS=linux GOARCH=arm64 CGO_ENABLED=1 CC=aarch64-linux-gnu-gcc go build -tags gms_pure_go -ldflags="-X main.Build=<short commit> -X main.Commit=<full commit>" -o bin/bd ./cmd/bd
   ```

   `<short commit>` is what `git rev-parse --short HEAD` prints in that checkout. It must equal the
   build id the host's `bd version` prints, character for character; the recordings so far used the
   eight-character form. `<full commit>` is `git rev-parse HEAD`. The fork's release config,
   `.goreleaser.yml`, builds `bd-linux-arm64` with the same tags, the same two `-X` flags,
   `CGO_ENABLED=1` and `CC=aarch64-linux-gnu-gcc`, and adds `-s -w`, `main.Version` and `main.Branch`,
   which the recordings did not set.

   **Not verified.** That this command reproduces the host's `bd version` line (the guard compares
   release, build id, commit and schema level), and that `aarch64-linux-gnu-gcc` is available on the
   Mac that runs the recording.

3. **Start a throwaway Dolt server.** Run
   `docker run -d --name <name> -e DOLT_ROOT_HOST=% -p 127.0.0.1:<free port>:3306 dolthub/dolt-sql-server:<version>`,
   with `<version>` 2.2.0 for the first recording and 2.7.2 for the second. Wait until
   `docker logs <name>` shows `Ready for connections`. In the driver, `trap` the exit so the
   container is removed (`docker rm -f <name>`) however the run ends.
   *Why:* the recording must never touch the town's Dolt server, and a trap keeps a failed run from
   leaving a container behind.

4. **Set the environment.** Export
   `BEADS_DOLT_SERVER_HOST=127.0.0.1 BEADS_DOLT_SERVER_PORT=<port> BEADS_DOLT_PORT=<port> BEADS_DOLT_SERVER_USER=root`,
   using the same `<port>` as step 3. Do not set `BEADS_TEST_SERVER`: the recorder sets it for the
   container itself.
   *Why:* the guard refuses port 3307 (the town's port), a non-local host and an environment with no
   port, because each would let bd use the town's server.

5. **Use a clean working directory.** `$RUN` must hold no `.beads` and must sit under no symlink.
   Pass `-scratch $RUN/scratch`, and keep the scratch out of any `.beads` tree, the town's or a rig's.
   *Why:* `bd init` walks up to the nearest `.beads`, so a scratch under one is refused, and the
   guard refuses a workspace root as the working directory.

6. **Record, then verify.** Run
   `bdshim-record -bd-image bdshim-rec:<tag> -fixture $REPO/cmd/bdshim/testdata/fixture.jsonl -scratch $RUN/scratch -out $REPO/cmd/bdshim/testdata/golden`,
   then the same command with `-check`. The `-check` run must list nothing and exit 0.
   *Why:* `-check` proves the goldens on disk match what the recorder captures now.

7. **Confirm cleanup, and add the row.** Before step 3, note the town's Dolt database list. After it,
   the list must be unchanged: `gt dolt status` shows no `testdb_` orphans. Confirm the container is
   gone (`docker ps -a --filter name=<name>` lists nothing). A new golden needs its row in
   `differentialRows` (`internal/bdshim/differential_helpers_test.go`) in the same landing, or the
   differential test fails.
   *Why:* an orphan database on the town's server is cruft no cleanup owns, and a golden without a
   row is one the differential test cannot find.

8. **Run under a slot when the town is loaded.** Run the driver as
   `gt slot run --role <rig>/<you> -- <driver command>`, as `docs/reference.md` describes.
   *Why:* both recordings so far ran this way, so the runbook does not record a different path.
