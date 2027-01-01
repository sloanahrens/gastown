# Testing

Before you write or convert a test in this repository, read this page. It covers the rules that `internal/testpolicy` enforces, the seams that let unit tests avoid real processes and real time, and the procedure for converting a package. The worked examples come from the two packages converted first: `internal/tmux` and `internal/slot`.

## The gate

Three Makefile targets are the test tiers, and `make test` runs all three in order for a human. CI, the land path and a human at a shell run them verbatim; the landing gate is the one place lint, build and tests run. The Makefile header states the same contract.

| target | runs | Docker | when |
|---|---|---|---|
| `make gate` | the exec-tax preflight, then the branch checks `go run ./internal/presubmit/cmd/testwaits`, `go run ./internal/presubmit/cmd/gomodrationale`, `go run ./internal/presubmit/cmd/unwired` (advisory: a failure warns and the gate continues) and `go run ./internal/presubmit/cmd/hooktests` (testwaits, gomodrationale and hooktests fail the gate; hooktests runs `TestIntegrationPrePush` in `./internal/makegate` with `-tags integration`, the integration test a change under `.githooks/` requires, and nothing when the branch leaves `.githooks/` alone), then `go build ./...`, then the unit tier: `make gate-test`'s `go test` over every package, its parallelism cut to the quota `go run ./internal/testpolicy/cmd/cpuquota` reads, through go test's result cache, `internal/cmd` and `internal/beads` included (there is no slow tier since gt-ik4a1.9); its `-json` stream goes through `internal/testpolicy/cmd/tierwall` (see its package doc for what it prints and the series it appends, or prints into the job log in CI, gt-u0up0, gt-0fwgr3), run beside `make lint` (held to `--concurrency=4` and the changed-files scan), the machine-readable stdout check `go run ./cmd/machinecheck` (gt-fmaalx, its build held to `-p=2` through GOFLAGS), the integration vet: `go run ./internal/testpolicy/cmd/integrationvet` type-checks every package the tag adds files to, and the red-on-base check; then the error-branch check `go run ./internal/presubmit/cmd/errbranch` on the unit tier's own cover profile, which fails an error return the branch adds that no unit test executes (gt-2jcpvh), and when the unit tier fails the same check also runs with `-stream` before the stream file is removed, printing the untested error branches of the packages that passed and ignoring its status (gt-vhbq09); the red-on-base check `go run ./internal/presubmit/cmd/redbase -base $(PRESUBMIT_BASE)` starts beside the unit tier at nice 19 and is waited for after the error-branch check and before the verdict; it judges the new and changed tests the branch adds against the merge base: a change touching no file outside `_test.go`, `.md` and a Go source file changed only in comments and layout is not judged and the report says so, and otherwise it fails only when no new or changed test is red on the base (gt-kelgqa, gt-2x1etm); a failed earlier stage keeps its own verdict and ignores redbase's; when the unit tier and vet pass, a failed lint exits non-zero with `gate: FAILED at lint`, else a failed machine check with `gate: FAILED at machinecheck`; each check prints a `gate: check <name> <seconds>s` line as it ends; the unit tier and vet statuses and the wall go to `internal/testpolicy/cmd/gateverdict`, which prints the final line; `make gate` also prints two `tierwall: host:` lines (gt-caf5pu): `at=start`, from `tierwall -probe` before redbase and integrationvet start, so no gate job is running, and `at=end`, which the report prints after the suite and which may share the CPU with integrationvet, redbase, lint and machinecheck; each shows the host's load1 and the time of one fixed single-threaded CPU loop, so a slow loop says the host is slow and a steady loop with slow packages says the code; every tierwall report, the tier sweep's too, prints the at=end line | never | before every landing |
| `make presubmit` | `make lint`, then `go build ./...`, then, when the branch changed a .go file, the integration vet (`go run ./internal/testpolicy/cmd/integrationvet`, gt-edlvvt), then `go test` of only the packages the branch changed against `origin/main` and of the tree-wide guard tests its changed paths trigger plus the guards marked `always` in `treeWideGuards` (`internal/land/changed.go`), both from `internal/land/cmd/changedpkgs`, then `internal/presubmit/cmd/errbranch` on the cover profile that test run wrote: an error return the branch adds that no unit test executes fails it (gt-b9j3o.5); then `internal/presubmit/cmd/gomodrationale` judges the branch's commits: a commit that changes a go.mod or go.sum file without a `Rationale:` line after its subject fails it (gt-b9j3o.6); then `go run ./internal/presubmit/cmd/testwaits` fails the branch when it adds a test wait with no bound; then a built gt runs every --json and --quiet command in an empty temp town, and the machine-stdout check judges its stdout (`go run ./cmd/machinecheck`, gt-keakj): a run that exits non-zero or times out is skipped and listed with its reason, so only the runs that exit zero are judged; no drift guard, no budget runner | never | a command a person may run: the rig's Forgejo CI gate runs the full `make gate` on the candidate branch, and a rig may set `merge_queue.presubmit_command` so that `gt done` checks nothing (gt-ssyxd, gt-fn9e6.32) |
| `make test-slow` | `make gate`. An old alias: the name outlived the slow tier it once ran, and the Makefile keeps it | never | nothing runs the alias after a landing: its target is the gate, whose tests run on every landing candidate in the gate workflow (`.forgejo/workflows/gate.yml`, `land/**`) |
| `make test-integration` | `go test -tags integration ./...` with no name filter, then every package in `internal/testpolicy/docker.txt` whole | yes, under `gt slot run` | the tier sweep runs the tier (every package), and on a push to main the post-land-integration workflow runs the integration tests the landing changed |
| `make test-integration-wall` | `make test-integration`'s two commands, each `-json -count=1`, through `internal/testpolicy/cmd/tierwall`: a line per package, slowest first, then the tier's wall against the 90s bar. `-count=1` keeps the wall an uncached run, so a repeat cannot pass on a cached number (gt-gq4gl). It fails nothing on wall; `TIERWALL_FLAGS=-max-wall=90s` asks it to (gt-ik4a1.4.5) | yes, under `gt slot run` | on request: the measurement is taken on request, and no cadence waits on it (gt-ik4a1.4) |

`make presubmit` has no wall limit: each `go test` it runs carries `-timeout 10m`, and its last line prints the wall. Its cost is unbounded: a change in a widely imported package such as `internal/beads` or `internal/config` selects many importers, and each one runs.

Writing a guard test that reads files its own package does not own, such as one that walks `internal/` for a banned symbol? The gate's unit tier runs every package, so the guard runs at landing; to have `make presubmit` run it early on the branch, add it to the table in `internal/land/changed.go` with the paths it reads, and `internal/land/changed_test.go` fails until it is sampled there. A guard that walks the whole tree has no path to trigger it: mark its entry `always` in `treeWideGuards`, and presubmit runs it on every non-empty diff (gt-t4rchq). Every presubmit pays for an `always` entry, so mark one only when a landing missed a change no path predicate could catch; the comment on the table names the entries left out and why.

Adding a branch check? Judge the branch in `internal/presubmit` over readers — the diff and whatever else the check reads — so its tests run no process, and write the command that reads the real files under `internal/presubmit/cmd`. Wire it into the landing gate rather than `make presubmit` alone: the Makefile calls it from `gate-branch-checks` (before lint) or `gate-test` (after the build), as it calls `internal/land/cmd/changedpkgs` for presubmit.

A nested module is invisible to `go test ./...` and `golangci-lint` at the root. The Makefile's `NESTED_MODULES` (plugins and `tracker/`) are built by the gate and presubmit; `TESTED_MODULES` (today `tracker/`, the town tracker) are also vetted and tested after the root suite in `make gate`, tested by `make presubmit` when the branch changes them, and linted by `make lint`. Add a module to `TESTED_MODULES` only with its own cases in `internal/makegate`, beside those in `tracker_integration_test.go` (integration tier, so the landing gate does not run them). `tracker/` tests that need a real PostgreSQL 17 (`tracker/store/pgtest`) carry the `integration` tag and run in `make test-integration`, not in the gate; set `TRACKER_PG_BIN` when `postgres` is not on `PATH` or in the Homebrew keg.

Exit codes, for every target:
- 0 means green.
- Anything else means red. make exits 2 when a recipe fails and 130 when it is interrupted.

Decide on the exit code only, never on the output. For a human reading the log, a lint failure prints its make error line and ends with `gate: FAILED at lint`, and another stage ends with a `gate: FAILED at <stage>` line on stderr.

A package that takes more than `testpolicy.FastTierMaxWall` of wall time gets a `TIER:` line naming it, and only `make tier-check` prints that line: its budget runner is the one that judges a package's wall and CPU (see [The time budget](#the-time-budget)). `make gate` judges the tests alone, so a landing is never refused for contention although wall time varies 1.5-3x with host load. `make tier-check` runs that runner with the wall check failing (`-strict-wall`), so drift is still caught. The daemon runs that check once a day in a sweep Job (see [The time budget](#the-time-budget)), and nothing runs it as a landing gate. When it names a package, make its tests faster: there is no slow tier to move it to (gt-ik4a1.9).

`make tier-check` still fails closed on output it cannot read (no package summary lines, or an unreadable time), since that is not a load effect.

The gate also names a host that is not computing, and fails no check for it (gt-2ycne.1). First it runs the exec-tax preflight, `go run ./internal/exectax/cmd/preflight`: ten fresh programs written and exec'd, timed, and — over `operational.health.exec_tax_red` (50 ms by default, the same setting `gt status --line` judges the daemon's own probe by) — it prints `gate: WARNING exec tax <N> ms/exec in this process tree`. That warning fails nothing: the gate's verdict is the tree's tests, and a loaded host is not a defect in the branch. The landing worker keeps it in the landing record's `gate_result`, which is also the bead's LANDING RECORD note (`internal/land/gate.go`, `parseWarnings`). `make tier-check`'s budget runner prints the other warning, `gate: WARNING packages mostly waiting, not computing` with the five longest, when the median judged package's wall time is over `testpolicy.IdleWall` while its CPU time is under a tenth of that wall time.

The integration vet is a Go command (`internal/testpolicy/cmd/integrationvet`) that `make gate` runs beside the unit tier, and that `make presubmit` runs after its build when the branch changed a .go file: it type-checks every package the integration tag adds files to, so an integration-tagged file that stops compiling is refused at landing instead of at the tier sweep (gt-w3aby, gt-edlvvt). When the unit tier and vet are judged, the gate's last line is `internal/testpolicy/cmd/gateverdict`'s, which takes both stage statuses and the wall, names a red stage (`gate: FAILED at integration vet`) and exits 1; a failed lint or machine check exits before it with `gate: FAILED at lint` or `gate: FAILED at machinecheck`. The integration tier keeps the tests themselves.

`make gate` never starts a container and never takes the container-gate slot. Its recipe writes `GT_TEST_DOCKER=0` itself, so an inherited value cannot turn containers on. Do not wrap it in `gt slot run`. `make test-integration` writes `GT_TEST_DOCKER=1` and does start containers, so it runs under `gt slot run`.

A whole-tree run takes the slot even when it starts no container: the pool caps the full-suite class at one holder townwide, so name the role `<rig>/<who>/full-suite` when you wrap one (`gt slot run --role gastown/crew/<who>/full-suite -- make test`). This is what keeps several whole-suite runs from starving the landing gate (gt-dhcmp); details in [Reference](reference.md), "Whole-tree runs are capped". The tier sweep takes the token itself as `<rig>/tier-sweep`, and is the only full-suite holder its stage runs under.

A sweep that makes its own log directory (`tier-sweep.*` in TMPDIR) removes it after a GREEN run and prunes old ones beside it. A command line naming an unknown tier prunes nothing, and when the first tier is unknown the run removes its own directory. A tree that cannot be removed is made writable and tried once more (a Go module cache is read-only); a prune that still fails says how many directories stayed.

Both container targets also write `GT_TEST_DOLT_INIT_CONCURRENCY` at the scheduler town slot count — 8 since gt-ik4a1.4.14, which measured it against 4 — declared by `internal/cmd`'s `schedulerTownSlots`. Package `beads` reads it at `init()`, so it has to be in the environment before the test binary starts, and a town slot cap wider than the pool's default of 4 just queues the inits (gt-ik4a1.4.9, gt-ik4a1.4.12). `TestMakefileHandsTheContainerOptInToTheSuite` and `internal/makegate/testintegration_integration_test.go` read the count from that declaration, so raising the slot cap without the recipes fails a test. That makegate case is in the integration tier, which the landing gate does not run.

The integration tier runs every test in an integration-tagged file; the tag selects the tier, and the name does not. No `-run` name filter, because a filter admits only the names it matches and the tag never says which those are: a file tagged with a second tag, or naming its tests something else, is skipped silently — `-run '^TestIntegration'` left ~120 of them running nowhere (gt-ik4a1.2).

A test in this tier that cannot pass gets one of two answers, never a filter:

- **delete it**, naming it and the reason in the commit that deletes it, as the triage rules below require; or
- **skip it in place**, with the blocker named — a bead id and the evidence — so the missing coverage is visible in the run.

`TestIntegrationTestIntegrationPassesNoRunNameFilter` and `TestIntegrationTestIntegrationNoFilterCheckRejectsTheRecipeThatPassedRun` in `internal/makegate` pin the no-filter rule and exercise it on the recipe this target carried before gt-ik4a1.2; they are integration-tier tests, so the landing gate does not run them.

The bd gateway's real-bd proofs in `internal/bdgateway` skip unless their inputs are set, and `proofPrereqs` names every missing one in the skip line. Set `BD_PROOF_BEAD` (a bead id the Dolt database holds) and `BEADS_DOLT_SERVER_HOST` with `BEADS_DOLT_SERVER_PORT` (the town's Dolt endpoint, which `gt dolt status` names), point `BD_REAL_BIN` at a native bd at the town's schema, and set `BD_PROOF_REQUIRE=1` so a missing input fails instead of skipping; run the proof by hand from the repository root with `BD_PROOF_BEAD=<bead> BEADS_DOLT_SERVER_HOST=127.0.0.1 BEADS_DOLT_SERVER_PORT=3307 BD_REAL_BIN=<bd> BD_PROOF_REQUIRE=1 go test -tags integration ./internal/bdgateway -count=1`.

A package whose unit-tier test files call a container entry point is Docker-backed. The entry points are the `testutil` Dolt helpers, `WithDolt`, `DockerTestsEnabled` and `beads.RunTestContainerInit`. In `make gate` those tests skip, and `make test-integration` runs them. `TestDockerTier` in `internal/testpolicy` keeps `docker.txt` exact:
- it fails on a Docker-backed package that is not listed;
- it fails on a listed package that no longer calls an entry point.

`TestIntegrationGateRunsBuildThenUnitTierWithLintBeside`, `TestIntegrationGateNeverTakesTheSlot`, `TestIntegrationGateWritesTheContainerOptInOff`, `TestIntegrationTestIntegrationSetsTheTestDoltInitPoolToTheTownSlotCount`, `TestIntegrationGateRetiredTargetsAreGone` and `TestIntegrationTestIntegrationRunsEveryPackageInDockerTxt` in `internal/makegate` pin the contract through a dry run of make (its `-n` flag) or, for the retired targets, the Makefile text: the stage order, no `gt slot run`, the opt-in written off, the test-Dolt init pool at the town slot count, the deleted targets gone, and every `docker.txt` package in the integration tier; they are integration-tier tests, so the landing gate does not run them.

## Two tiers

| tier | what runs | build tag | test names | command |
|---|---|---|---|---|
| unit | in-process only: fakes, fake clock, `t.TempDir`, `git` (not in a package listed in `gitfree.txt`) | none | `TestX` | `make gate` |
| integration | real tmux, Docker, bd, Dolt, the gt binary, real processes | `//go:build integration` | `TestIntegrationX` in a converted package (`integration-name` fails any other `Test…` name except `TestMain`; packages in `unconverted.txt` are exempt until converted). The tier run has no name filter: the build tag alone selects it | `make test-integration` |

### The time budget

The daemon runs the same budget check daily. At the end of a gastown sweep it starts the check when the last budget record (`gastown-budget.json`) is 24 hours old or more. The check runs `go run ./internal/testpolicy/cmd/budget -fast-tier -strict-wall -cpu-lines` in a sweep Job and holds no landing and no roll. A firm user-CPU overrun is confirmed at once unless excused below; any other overrun is confirmed only when the previous record held an overrun of the same package and kind. A confirmed CPU overrun files a bead, and a wall overrun files none. Each daily record also keeps, for each of the last seven runs that had `CPU:` lines, the user CPU of every judged package at 0.5 s or more, and takes a package's reference as its lowest figure in those runs (hq-bx6xu). The run's load factor is the median, over packages with both a reference and a figure this run, of this run divided by the reference; it is 1 when fewer than 10 packages compare and never below 1 or above 2. A CPU overrun whose seconds divided by the factor are at or under the 10 s limit is recorded as excused and is not confirmed, even when firm, and an excused overrun confirms nothing later; one still over after the factor is judged as before. A log with no `CPU:` line keeps the earlier runs and applies no factor.

`make tier-check` runs the budget runner over the unit tier, and the runner fails a converted package whose tests use more than 10 s of **user CPU**. It counts the test binary and every process the binary waited for, such as `git`, `bd` or a re-exec'd helper. The runner runs each test binary through itself (`go test -exec`), waits for the binary, and reads the CPU time that `wait4` reports.

The budget ignores wall time and system time because both depend on the host. User CPU barely moves with host load, while wall time and system time do (the `internal/testpolicy` and `internal/git` figures that showed this are in gt-ty2fy): parallel fork and exec contend inside the kernel, and macOS charges that contention as system time to the process that waits.

`make tier-check`'s runner fails a run only when its CPU measurement is trustworthy: at least one core's worth of the host's CPU (100/ncpu) was idle when the runner started, or `GATE_STRICT_BUDGET=1` is set. On a busier host, user CPU still rises a little because packages share cores and caches, so the runner prints each overrun as `BUDGET (reported only, ...)` and passes (gt-ik4a1.1, gt-3vbfn). The runner names the mode and the reading that decided it on its first line (gt-6rieh). A package that passes with no CPU measurement fails whatever the host looked like.

Wall time is still reported. Over-budget and tracked packages print it, and so does every judged package whose wall time is over 10 s while its user CPU is not, under "over 10s of wall time (reported only)". A test's work can happen outside the process tree the budget measures, such as in a daemon it started or a server it waited on, and that work shows up only in wall time. `-timeout 20m` in `make gate` remains the hang detector: go's 10-minute default is below what the slowest packages take on a loaded host. The static rules catch slowness that uses no CPU: `no-sleep` for sleeps and timers, and `no-network` for dials with deadlines.

`-exec` turns off go test's result cache for the converted packages in `make tier-check`, because a cached package runs no binary and there would be nothing to measure. A converted package that passes without a CPU measurement fails the run with a "CPU time was not recorded" line. So does a package in `overbudget.txt`. The runner never treats a missing measurement as under budget.

The wrapper passes the test binary's result through. A binary killed by a signal kills the wrapper with the same signal where it can (SIGKILL, SIGTERM, SIGINT and SIGHUP), so go test still prints `signal: killed`. For any other signal, the wrapper prints "test binary killed by <signal>" and exits 128+N. The wrapper forwards SIGINT, SIGTERM and SIGQUIT to the binary. When `-timeout` runs out, go test sends SIGQUIT to the wrapper, waits its WaitDelay, and then SIGKILLs the wrapper, not the binary. A test binary that ignores or survives SIGQUIT is therefore orphaned and keeps running after go test gives up on it. A Go test binary does not do this: it dies on SIGQUIT and on its own `-test.timeout` first.

The unit tier does no real I/O that carries a wall-clock timeout. That includes sockets and dials: a 200 ms dial in `internal/tmux` timed out under load (a 1-in-600 failure) and blocked other runs for 150 s in socket syscalls. The `no-network` rule enforces this for sockets, and the same rule applies by review to anything else with a deadline. Put such I/O behind a seam and script it; the filesystem through `t.TempDir` is fine.

The integration tier is only for tests that need the real tool. A test that moves there to escape a rule, such as a global swap, belongs in the unit tier behind a seam. Integration tests also follow the zero-flakes rule:
- They poll for the condition they need with a generous deadline (`eventually` and `integrationWait` in `internal/tmux`), never sleep for a guessed interval.
- A missing precondition fails the test instead of skipping it.

A test that needs a Dolt database on the shared test container leases one from the container's pool (`internal/testutil/doltpool.go`): an isolated `beads.Init` or `beads.RunTestContainerInit` for bd init, and `testutil.TakePooledSQLDatabase` for plain SQL. Never CREATE or DROP a database there; the teardown guard fails the package on one.
- A lease is the test's alone. When the test ends, passed or failed, the database is reset to the commit it was handed out at and goes back to the pool. A bd init lease ends once the directory the init ran in, which must be an absolute path under the test's `t.TempDir`, is gone.
- Do not remove or rename that directory before the test ends, for example with a `defer os.RemoveAll`. The pool takes the database back as soon as the directory is gone, while the test's own cleanups may still use it.
- Close every store and connection on the database before the test ends. A session still open at the release is killed, the database is taken out of the pool, and the test (or, for a bd init lease, the package) fails with the lessee's name. Otherwise the session could commit into the database the next test gets.
- A reset cannot restore `AUTO_INCREMENT` counters, so a database whose reset point has an `AUTO_INCREMENT` column is refused at release.
- The pool has a fixed size whatever `-count` says. A lease waits for a returned database and fails after two minutes; it never creates one. A test that holds more databases at once than the pool has needs a bigger `doltPoolSpares`.

`go test -tags integration` compiles both tiers together, so a package with a `TestMain` in each tier tags the unit-tier one `//go:build !integration` (see `internal/tmux/main_test.go` and `internal/tmux/testmain_integration_test.go`). A unit test must pass with no tmux, ps or docker on `PATH`.

## The tier sweep

`make gate` is the fast gate every landing runs: the unit tier in the table above. The integration tests and the race detector are too slow or too heavy for it. The *tier sweep* is the daemon patrol that runs them on a timer, as Kubernetes Jobs in the `gt-sweeps` namespace.

- **Cycle.** The sweep is off unless `daemon.patrols.tier_sweep.enabled` is true. The next cycle starts `daemon.patrols.tier_sweep.interval` after the last one ended (one hour when unset, and `60m` in this town since 2026-12-31; `gt config daemon get daemon.patrols.tier_sweep.interval` shows the live value). A cycle has one stage, integration with race, run as a Job that reports one summary line per tier. A cycle runs nothing when `origin/main` has not changed since it was last judged.
- **Image.** The Jobs run in the polecat image, not in `ci-base`, so a tool a test needs must be in the polecat image.
- **Container-backed packages.** A package listed in `internal/testpolicy/docker.txt` runs only when the change touched one of its trigger paths or the daily run is due. The other tiers run in every cycle that sweeps.
- **Slowest packages.** After a runner stage folds its result the daemon logs one line per tier, `tier_sweep: <rig>: <tier> slowest packages: <package> <wall>, ...`, naming the five slowest packages from the run's timings file; a run with no timings file logs nothing, and one whose file cannot be read logs `slowest packages unavailable`.
- **Skipped tests.** The race run and the integration tier, its container packages included, read go test's `-json` stream and end with one line naming the tests they skipped. A skip changes no verdict.
- **Integration-tagged race trial.** While `internal/tiersweep/race-trial.txt` holds its `integration-tagged` line, the race run ends by racing the tagged packages outside `internal/testpolicy/docker.txt`, at most once in 24 hours: a stamp beside `TIER_SWEEP_TIMINGS` records the last run. It is report only: its time, peak memory and counts go to one daemon log line, and it changes no verdict. A failed package raises a `race-trial-failed:<rig>` alert, cleared by the next clean trial.
- **A fully green cycle** does two separate things. For a rig that names a `merge_queue.forgejo.promote_target` and that the sweep covers, it promotes the commit to GitHub: a fast-forward push of the green commit to the rig's `main`. For a rig named in `daemon.patrols.tier_sweep.image_rigs`, it publishes the commit as a *green ref*, the branch `green/<sha12>` on Forgejo, which starts the `images` workflow.
- **Tests.** A sweep test daemon from `newTierSweepDaemon` stubs the daily budget check and joins it; a test of the check sets `tierSweepSeams.budget` to nil.

## The rules

`go test ./internal/testpolicy/` scans every package not listed in `internal/testpolicy/unconverted.txt`. It prints one line per violation: `file:line:col: [rule] message`.

| rule | a unit test must not |
|---|---|
| `no-sleep` | call `time.Sleep`, `time.After`, `time.AfterFunc`, `time.NewTimer`, `time.NewTicker` or `time.Tick` |
| `no-env` | call `os.Setenv`, `os.Unsetenv` or `t.Setenv` |
| `no-host-env` | read the developer's environment or home directory: call `os.Getenv` or `os.LookupEnv` on `SHELL`/`HOME` or on a name the scan cannot resolve to a string constant, call `os.UserHomeDir`, `os.UserConfigDir` or `os.UserCacheDir`, or use any of them as a value rather than calling it — as a call argument, a composite literal's value, an assignment or a return — since a seam handed `os.Getenv` reads the same environment a call does. Inject the value, or declare the read |
| `no-chdir` | call `os.Chdir` or `t.Chdir` |
| `no-skip` | call `t.Skip`, `t.Skipf` or `t.SkipNow` |
| `no-subprocess` | run `exec.Command` on anything but `git`; a package in `gitfree.txt` may not run git either (the `no-git` rule, [below](#no-git-in-a-converted-packages-unit-tier)) |
| `no-network` | dial or listen: `net.Dial*`, `net.Listen*`, `net.File*Conn`/`FileListener`, `httptest.New*Server`, or a `net.Dialer`/`net.ListenConfig` (literal, `var` or `new`). The check is syntax-only, so a Dialer reached through a type alias or a struct field is not caught. |
| `fake-clock-epoch` | call `clockwork.NewFakeClock()`, which starts at `time.Now()`; use `NewFakeClockAt` with a fixed epoch |
| `no-build` | run the `go` tool |
| `no-exec-files` | write a `#!` script or create or chmod a file with an execute bit |
| `no-global-swap` | assign a package-level variable |
| `parallel` | leave out `t.Parallel()` in a top-level `TestX` |

Two rules are checked at run time, by `internal/testutil/unittier`, because no syntax shows them. Both are off in the integration tier and when `GT_TEST_DOCKER=1` opts in to container tests.

- **No goroutine outlives the tests.** A goroutine a test starts, directly or through the code under test, must have returned by the time the test ends; stop it in `t.Cleanup` and wait for it. The check compares the goroutines running after `m.Run` with those running before it, gives a stopped one up to 2 s to return, and fails the run with a `GOROUTINE LEAK` block that prints each survivor's stack and the function that started it. It does not blame goroutines that package init started, the `os/signal` loop, or lumberjack's compression goroutine, which its `Close` cannot stop.
- **No test starts an external tool,** whether the test runs it or the code under test does: the static `no-subprocess` rule sees only the test's own `exec.Command`. Before the tests run, the check puts a refusing stand-in first on `PATH` for every tool in `unittier`'s `refusedTools`, whether or not the host has it: bd, gt, dolt, tmux, go, docker, the shells, ps, lsof, which, find, sleep and the other tools production code runs by name. A stand-in records the call, prints why and exits 1, and the run fails with a `SUBPROCESS TRIPWIRE` block listing each call's directory and arguments, even when the code under test tolerated the error. git is not on the list: `gitfree.txt`, `WithoutGit` and `realgit.txt` govern it ([below](#no-git-in-a-converted-packages-unit-tier)). A tool started by absolute path, or the test binary re-executing itself, is not seen. The harness's own setup runs `go env` before the stand-ins go up, and its teardown runs `tmux kill-server` only when a test started that server.

A package whose unit tier still starts a tool names it in its `TestMain`: `testutil.HermeticMain(m, testutil.AllowTools("bd", "tmux"))`, or `unittier.Main(m, unittier.AllowTools(...))`. That is the baseline, and it only shrinks: `TestAllowedTools` in `internal/testpolicy` fails when the names passed to `AllowTools` across the tree are more or fewer than `maxAllowedTools`, and `go test -run 'TestAllowedTools$' -v ./internal/testpolicy/` lists them per package.

The checks run only where the package's unit-tier `TestMain` runs them, so every package has one: `testutil.HermeticMain` (or `StartHermetic` and `Finish`) runs them, and a package that does not need the harness, or that `testutil` imports, uses

```go
func TestMain(m *testing.M) {
	os.Exit(unittier.Main(m))
}
```

`TestUnitTierMain` in `internal/testpolicy` fails on a package whose unit tier has test files but no such `TestMain`.

The rules for production code, and for the tree as a whole, are:

| rule | meaning |
|---|---|
| `prod-no-sleep` | a package that imports clockwork must not call `time.Sleep`; sleep through the clock |
| `prod-no-setenv` | non-`main` code must not mutate the process environment |
| `integration-name` | a test in an integration-tagged file must be named `TestIntegration…` |
| `fake-contract` | a `…fake` package must export a `Run…Contract`, and an integration test must call it |
| `allow-reason` | an exemption must carry a reason |
| `allow-tools` | an `AllowTools` argument must be a string literal, so the baseline can count it |

An exemption is a comment on the offending line or the line above it:

```go
//testpolicy:allow no-subprocess — reason the rule cannot hold here
```

`TestPolicy` logs every exemption it honors. Exemptions are for a real exception; a converted package normally has none, and `internal/tmux` has none. When a test needs real processes, move it to the integration tier instead of exempting it.

### The env-print rule

`TestEnvArgsGuardOnTree` in `internal/modguard` walks every `*_test.go` under `internal` and `cmd`, build-tagged files included, and reports a `Fatal`, `Fatalf`, `Error`, `Errorf`, `Log` or `Logf` call whose arguments print an environment: an argument that is `os.Environ()`, a plain identifier named `env`, `environ`, `cmdEnv` or `gotEnv`, or one of those passed to a `fmt.Sprintf` in that argument (gt-0wddch). A failure message reaches an agent's conversation, and a credential placeholder there ends the seat, so the message names the key or a count instead: `t.Errorf("env has %d entries, want %d", len(env), len(want))`. The scan does not follow a value: an index, a field, a slice or a variable reached any other way is out of scope.

A call that must print an environment carries the marker trailing it on the call's line. The marker exempts that one call and no other: another call on the same line, or a call on a later line, is judged on its own. The reason names the value printed in its place:

```go
t.Errorf("endpoint = %v", env) // testpolicy:env-print-ok a host and a port
```

The marker is separate from `//testpolicy:allow`: `TestPolicy` does not read it, and `TestEnvArgsGuardOnTree` does not read `allow`.

## Seams

A type that runs programs or reads the clock gets two unexported fields, with nil meaning "use the real one". A struct literal such as `&Tmux{}` then keeps working, and tests set both fields.

### The exec runner

From `internal/tmux/exec.go`:

```go
// execFunc runs a program and returns its stdout and stderr. Tmux sends every
// tmux, ps and kill invocation through one, so tests can record and answer
// them without starting processes.
type execFunc func(ctx context.Context, name string, args ...string) (stdout, stderr []byte, err error)

func (t *Tmux) runner() execFunc {
	if t.exec == nil {
		return realExec
	}
	return t.exec
}
```

Every call goes through `t.runner()`: tmux, `ps` and `kill`. So does a helper built inside a method. `killSplitBrainSession` used to call `NewTmuxWithSocket("default")` and so escaped the seam; it now calls `t.withSocket("default")`, which copies both fields. Package-level helpers take the runner as their first parameter, for example `getAllDescendants(ex execFunc, pid string)`. If an error has to carry an exit code, match it through `interface{ ExitCode() int }` rather than `*exec.ExitError`, so that a fake can produce one too.

The tests build the Tmux in the test file, never in production code (`internal/tmux/helpers_test.go`):

```go
func newTmuxForTest(socket string, ex execFunc, clk clockwork.Clock) *Tmux {
	return &Tmux{socketName: socket, exec: ex, clock: clk, getenv: func(string) string { return "" }}
}
```

A test then asserts what was sent (bucket T below). `scripted` in `helpers_test.go` records every call, with the `-u -L <socket>` prefix split off:

```go
func TestHasSessionSendsHasSession(t *testing.T) {
	t.Parallel()
	s := newScripted(nil)
	tm := newTmuxForTest("gt-test-x", s.exec, nil)
	ok, err := tm.HasSession("alpha")
	if err != nil || !ok {
		t.Fatalf("HasSession = %v, %v; want true, nil", ok, err)
	}
	want := tmuxCall{name: "tmux", socket: "gt-test-x", args: []string{"has-session", "-t", "=alpha"}}
	if calls := s.all(); len(calls) != 1 || !reflect.DeepEqual(calls[0], want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
}
```

For bigger tests the package has more helpers:
- `bySub` answers `scripted` from a map keyed by subcommand.
- `fakeServer` (`fakeserver_test.go`) is a small stateful model of a tmux server and the process table that `ps` and `kill` see.
- `fakeSockets` (`fakesockets_test.go`) scripts the socket directory behind the `socketOps` seam.

Every argv-level emulator, and every canned stdout or stderr, is checked against the real tool by a differential integration test. The test replays the argv the package sends against the real tool and against the emulator, and compares exit status, error family and output. Values that differ by nature (pids, ids, paths, timestamps) are compared only as empty or non-empty. When a unit test asserts an error, the canned stderr must be the real tool's words. In tmux 3.7c, `send-keys` to a missing session says "can't find pane", not "can't find session", and a test that invented the latter hid a real bug: `WaitForIdle` never saw that the session had gone.

In `internal/tmux`, `TestIntegrationFakeServerMatchesTmux` pins these:
- every subcommand fakeServer answers, for a live target, a missing target and no server
- live pane content from `capture-pane`, with and without `-S`
- every `#{...}` format fakeServer expands
- `list-panes -s` and `-a`
- a live `respawn-pane`
- the canned `list-keys` table the binding tests use

What it does not pin, and why that is acceptable:
- fakeServer's agent-composer rendering and its `ps` process table: they model an agent TUI and the kernel, which no tmux replay can check.
- The dialog, spinner and transcript fixtures: they are verbatim captures from real sessions, each saying where it came from.
Keep new canned answers inside the pinned set, or extend the test.

Other environment reads go through a seam too. Methods read `$TMUX` and `GT_ROOT` through `t.env`, and `newTmuxForTest` gives each test an empty environment.

### Interface seams

When a collaborator is a whole service rather than one program, inject an interface. `internal/slot` does this with `ContainerRuntime` (`internal/slot/gate.go`):

```go
type ContainerRuntime interface {
	List() ([]string, error)
	Remove(id string) error
	Info() (VMInfo, error)
}

// WithRuntime sets the Docker runtime the gate checks.
func WithRuntime(r ContainerRuntime) Option { return func(g *Gate) { g.runtime = r } }

// WithClock sets the clock the gate's waits and timestamps run on.
func WithClock(c clockwork.Clock) Option { return func(g *Gate) { g.clock = c } }
```

Its tests hand `NewGate(WithRuntime(&fakeRuntime{...}), WithClock(clk))` a scripted `docker ps` listing (`internal/slot/helpers_test.go`).

### The page

Before writing a dashboard page test, read this. `internal/dashboard/page_harness_test.go` runs index.html's own script in a pure-Go JavaScript engine (`github.com/dop251/goja`, a test-only dependency) over a DOM stub, so a page test calls one of the page's functions and reads back the element it drew (gt-tq4ee):

```go
dom := newPageDOM(t)
dom.call(t, "renderHealth", map[string]any{"verdict": "degraded", "causes": []any{...}})
if pill := dom.element(t, "verdict"); pill.Class != "pill degraded" {
	t.Errorf("#verdict wears %q", pill.Class)
}
```

Reading index.html as a string — what every page test did before this harness — checks that a function mentions the right names, not that it draws anything. A renderHealth that painted every verdict grey, `pill unknown`, passed those tests and fails this one: each case runs the function over a reading and reads the page's own output. `dom.call` fails on a function the page no longer declares, so a test naming a dead function is a red test rather than a passing one that checks nothing.

The stub is the browser the page runs in, and it is small on purpose: the render functions build elements, so `createElement`, `append`, `textContent`, `className`, `classList`, `hidden` and `title` carry them. Two limits keep it honest. `getElementById` answers only for the ids index.html's markup carries, read from the file, so a render into an id the markup dropped fails instead of passing against a stub that invents elements. And time is the test's: `Date.now` reads a fake clock that moves only when a test calls `__advance`, which runs the timers that come due in order, so nothing redraws or reconnects behind a test that only reads. A test that needs more DOM adds it to the stub in the same change.

The page's grid is built the same way: `pageSections` reads every `<section>` in index.html's `.grid`, so `document.querySelectorAll` hands the page real sections and the fold tests drive the folds the page makes (`fold_page_test.go`). `newPageDOMStoring` prefills storage with what a previous load left; `newPageDOMNoStorage` loads over a browser that refuses it.

The engine is a library, not a tool: nothing here starts a process, sleeps, reads a clock or opens a socket, so the unit tier stays hermetic and no rule in [The rules](#the-rules) needs an exemption for a page test.

### The clock

Every sleep, deadline and time read goes through `clockwork.Clock`:

- `t.clk().Sleep(d)`
- `t.clk().Now()`
- `t.clk().Since(x)`
- `t.clk().NewTimer(d)` (read it with `.Chan()`)
- `clockwork.WithTimeout(ctx, clk, d)` for a context deadline

Fake clocks start from a fixed epoch: `newFixedClock()` returns `clockwork.NewFakeClockAt(testEpoch)`. Never seed one from `time.Now()`, and date fixtures (stamps, activity times) from the same epoch. `clockwork.NewFakeClock()` is `NewFakeClockAt(time.Now())`, so the `fake-clock-epoch` rule bans it in unit tests.

When a context may be clock-driven, check `ctx.Done()` rather than calling `ctx.Err()`, because a clock-driven context's `Err` blocks until the context is done. A package-level variable that exists only so tests can shrink an interval goes back to being a `const`; the fake clock moves past the real value instead.

Tests move time with `driveClock`. Both converted packages define their own copy of it in `helpers_test.go`:

```go
// driveClock advances clk by step every time a goroutine blocks on it, until
// done delivers a value. It fails the test if nothing blocks within 10 s.
func driveClock[T any](t *testing.T, clk *clockwork.FakeClock, step time.Duration, done <-chan T) T {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		blocked := make(chan error, 1)
		go func() { blocked <- clk.BlockUntilContext(ctx, 1) }()
		select {
		case v := <-done:
			return v
		case err := <-blocked:
			if err != nil {
				t.Fatalf("nothing blocked on the fake clock: %v", err)
			}
			clk.Advance(step)
		}
	}
}
```

This replaced an 8 s real poll (bucket L):

```go
func TestAcceptWorkspaceTrustDialog_InvalidSession(t *testing.T) {
	t.Parallel()
	pane := &fakePane{dead: true}
	s, err := runDialog(t, pane, func(tm *Tmux) error { return tm.AcceptWorkspaceTrustDialog("gt-x") })
	if err != nil {
		t.Fatalf("expected nil error for nonexistent session, got: %v", err)
	}
	if n := len(s.find("capture-pane")); n < 2 {
		t.Errorf("capture-pane calls = %d, want retries across the poll window", n)
	}
}
```

`driveClock` advances whenever anything is waiting on the clock, so it suits code that has one sleeper at a time. With two sleepers, such as a context deadline plus a sleep, it can move time past the second before the goroutine the first one woke has run. In that case wait for both and advance by hand:

```go
if err := clk.BlockUntilContext(t.Context(), 2); err != nil {
	t.Fatal(err)
}
clk.Advance(2 * time.Second)
```

## Fakes and contracts

A fake that stands in for a collaborator in other packages' tests lives in its own `<pkg>fake` package, for example `internal/tmux/tmuxfake`. It exports a contract suite in a non-test file so that both tiers can import it:

```go
// Sessions is the session-lifecycle surface that both the fake and *tmux.Tmux provide.
type Sessions interface { /* ... */ }

// RunSessionsContract checks the behavior every Sessions implementation must share.
func RunSessionsContract(t *testing.T, newImpl func(t *testing.T) Sessions)
```

Run the contract in both tiers. In the unit tier, run it against the fake:

```go
func TestFakeSessionsContract(t *testing.T) {
	t.Parallel()
	RunSessionsContract(t, func(t *testing.T) Sessions { return New(clockwork.NewFakeClock()) })
}
```

In the integration tier, run it against the real implementation (`internal/tmux/contract_integration_test.go`):

```go
//go:build integration

func TestIntegrationSessionsContract(t *testing.T) {
	tmuxfake.RunSessionsContract(t, func(t *testing.T) tmuxfake.Sessions {
		tm := tmux.NewTmuxWithSocket(constants.TestSocketName("gt-test-contract"))
		t.Cleanup(func() { _ = tm.KillServer() })
		return tm
	})
}
```

Write the integration runner first. If a contract case fails against the real implementation, the contract is wrong: correct it to what the real system does, then make the fake copy it. Every behavior the fake claims should be pinned by a contract case. That includes the error and missing-object paths, not only the happy path: `RunSessionsContract` pins no-server, missing-session (kill, pane command, capture, send, environment), unset-variable and create-validation behavior.

## Seams for external tools

An external tool such as git, bd or tmux gets one seam and one fake, whichever package calls it (gt-2wt0p):

- The tool's adapter package owns its command lines. Only `internal/git` builds git argv, only `internal/beads` builds bd's and only `internal/tmux` builds tmux's. The adapter's own tests answer its exec runner with canned output (see [The exec runner](#the-exec-runner)); `internal/git` does this through `Git.exec` and `scripted` in `internal/git/helpers_test.go`. `internal/doltserver`, the Dolt adapter, does it through `host` (`internal/doltserver/host.go`): the environment, commands, process starts and signals, TCP probes, SQL connections and clock it uses, answered in its unit tests by `fakeHost`, a process table and scripted command output in memory.
- A consumer depends on a narrow interface that it declares itself, made of the domain methods it calls on the adapter. `internal/land`'s `Repo` lists `Rev`, `IsAncestor`, `MergeNoFF` and the rest of what a landing needs. `*git.Git` satisfies it in production, and the consumer's tests pass the fake. A consumer never sees argv.
- Each tool has one shared fake: `internal/beads/beadsfake`, `internal/tmux/tmuxfake` and `internal/git/gitfake`. A consumer does not write its own. `gitfake` is an in-memory model of repositories: commits with parents and trees, refs, remotes and worktrees. It grows only by the methods a converted consumer needs.
- A contract suite pins the fake to the real tool, as in [Fakes and contracts](#fakes-and-contracts): the unit tier runs it against the fake and the integration tier against the real adapter. A behavior the fake has but no contract case pins is not trusted.

When you convert a consumer's tests, delete by default:
- A slow test survives only if it asserts our logic, such as parsing, argument choice, a decision or error mapping. It then runs against the fake or canned output.
- A test that asserts the tool's own behavior through a thin wrapper is deleted.
- A multi-step workflow test whose value is the real tool's semantics moves to the integration tier. An adapter package may keep a meaningful set there, pruned of duplicates and of what the contract suite already pins. A consumer keeps one to three.
- Record every deleted test with its reason.

The two per-package argv fakes that predate `gitfake`, `internal/version/fakegit_test.go` and `internal/checkpoint/fakegit_test.go`, remain: both packages are converted and keep their own fakes. Moving them onto `gitfake` is a separate change.

### No git in a converted package's unit tier

The `no-subprocess` rule exempts git, but `TestRealGit` holds the unit tier of every package not in `gitfree.txt` to the same detection, and `realgit.txt` lists no file, so no unit test runs real git outside a listed package. A converted package gives up that exemption by adding its line to `internal/testpolicy/gitfree.txt`. `TestGitFree` then holds it to the `no-git` rule:
- Its unit-tier tests may not call `exec.Command("git", ...)`, build a real wrapper with `git.NewGit` or `git.NewGitWithDir`, or call `git.InitSubmodules`, `git.InitSparseCheckout` or `git.EnsureSafeMutationWorkDir` (unqualified inside `internal/git`). Nor may they call a top-level test helper of the same package that does one of those, directly or through another helper.
- Its unit-tier `TestMain` passes `testutil.WithoutGit()`. That option puts a git that refuses to run first on `PATH`, for git reached through production code, which the static rule cannot see. The refusing git exits 1 and records the call, and `HermeticMain` fails the run when any call was recorded, listing each one's directory and arguments under `HERMETIC TRIPWIRE`. So a refused call fails the run even when the code under test tolerated the git error and every test passed (gt-et9zp).

`go test -tags integration` compiles both tiers together, and the integration tier needs real git, so such a package has two TestMains, one per tier:

```go
//go:build !integration

func TestMain(m *testing.M) {
	os.Exit(testutil.HermeticMain(m, testutil.WithoutGit()))
}
```

and the same without the option in a `//go:build integration` file. The list only grows: adding a package raises `minGitFree` in `internal/testpolicy/gitfree_test.go` in the same change. Because it only grows, the repo-root `.gitattributes` marks it `merge=union`, so two branches that each add a package line merge clean instead of landing as a conflict; `TestUnionMergeOnlyOnGrowOnlyLists` fails any `merge=union` path whose file does not carry the `This list only grows` header. An unlisted package is not checked by `TestGitFree`.

Every other package is held to a baseline instead. `TestRealGit` applies the same detection to the unit tier of each package not in `gitfree.txt`, and every test file it flags must be listed in `internal/testpolicy/realgit.txt`. A new file that runs real git fails the test, and so does a listed file that no longer does: delete its line and lower `maxRealGit` in `internal/testpolicy/realgit_test.go` in the same change. A listed file's package must also be in `unconverted.txt`, and `TestPolicy` keeps a package on `unconverted.txt` while `realgit.txt` lists any of its files, so a package whose unit tier runs git never counts as converted. `go test -run 'TestRealGit$' -v ./internal/testpolicy/` logs the real-git files per package and the converted share of test lines; `-seed-realgit` prints the list the tree needs.

## Converting a package

The commands in this section are for a person or a crew session. A polecat seat runs none of them: it writes the tests, and the landing gate runs the tests. Where a step asks for a coverage or timing figure a seat cannot take, the seat leaves that figure out and says so in its commit body.

### 1. Triage every test into one bucket

- **T (translation):** the test checks what a method sends. Rewrite it as a unit test that asserts the recorded calls.
- **L (logic):** the test checks parsing, detection, decisions or timeouts over output. Rewrite it with canned output and the fake clock. Pure functions only need `t.Parallel()`.
- **R (real):** the behavior exists only in the real system, such as tmux's `-S` history window, a hook firing, a process tree, or socket ownership. Move the test to an `_integration_test.go` file and rename it `TestIntegration<OldName>`. If it is about the fake's surface, add a case to the contract instead.
- **D (delete):** the test re-enacts something a T, L or R test already covers, exercises no production code, or asserts nothing. Record why. Every deleted test is listed by name, with its reason, in the commit that deletes it and in the MR body.

Keep the triage as a TSV (`file`, `test`, `bucket`, `reason`). The MR body is built from it.

A test that only `t.Log`s a mismatch, or that discards the error it is supposedly checking, asserts nothing. Its replacement must assert.

Keep the wiring guard when you add a seam. When an exported function becomes a thin wrapper that passes real values (`os.Getenv`, `time.Now`, `os.Stderr`, the town socket, `testing.Testing()`) into an unexported twin, tests of the twin no longer check that the wrapper passes the right thing. If the old test guarded that wiring, one test must still go through the exported function. Keep it in the unit tier if it can run without the real tool, or move it to the integration tier if it can't. Prove it: change the wrapper to pass the wrong value, and the test must fail. Two conversions lost guards this way: the events file under `go test` (gt-x9o), which could have written to the live town, and the town socket in `lock.CleanStaleLocks`.

An integration test must be able to fail. If the code under test starts by checking the same precondition the test checks, the test asserts nothing. A missing tool fails the test; it does not pass it.

### 2. Convert one file or group per commit

After each commit, run:

```bash
go test -count=1 ./internal/<pkg>/...
go test ./internal/testpolicy/ -run TestPolicy -count=1   # with the package temporarily unlisted
```

The file is finished when the policy prints nothing for it. Name the commit `<pkg>: convert <file> tests (T:n L:n R:n D:n)`.

### 3. Fix production bugs you find, test-first

A conversion often exposes a real bug: a seam that leaks, a timeout too tight for a loaded host, or a race. Fix it in the same branch:

1. Write the failing test and confirm it fails with the error seen in production.
2. Fix the bug in its own commit, whose message says what broke, why, and the evidence.
3. List the fix in the MR body.

If the bug is in another package, do not fix it there. Report it with `file:line` and the evidence.

Four bugs were found this way in `internal/tmux`:

- The gt-h9z socket probe allowed 1 s, which refused healthy servers under load. It now allows 5 s, and a test runs the slow server on the fake clock.
- `killSplitBrainSession` bypassed the injected runner.
- `WaitForIdle` never noticed a vanished session on real tmux, because tmux says "can't find pane". It polled out its whole timeout. It now stops at once (`ErrPaneNotFound`).
- A socket dial that timed out under load was read as "can't tell". The dead-socket cleanup then left the file, and the new-session guard refused the create. A timed-out dial is now retried on the clock.

### 4. Zero flakes

A flaky test is a bug in the test or in the code. It is never retried, skipped or quarantined. There are no reruns in CI, no `t.Skip` for "environment could not supply the precondition", and no quarantine list.

Nothing reruns a flaky test: a red candidate gate is a rejection. The rig's Forgejo CI gate runs the rig's gate command on the candidate branch, and when it goes red the landing worker hands the bead back to the polecat, quoting the CI log's failure excerpt as the rework. Nothing lands until the test is deterministic (gt-fn9e6.32; the flake-rerun policy, its `flake`/`test-budget` beads and the local gate it ran on were removed with the cutover).

Prove a fix under load before claiming it:

```bash
go test -count=20 ./internal/<pkg>/...                  # while another suite runs beside it
go test -race -shuffle=on -count=20 ./internal/<pkg>/...
```

Common sources of flakes, and their fixes:

| source | fix |
|---|---|
| process-wide state keyed by name (a lock map, a default socket) | give each parallel test its own key, for example `"gt-" + t.Name()` |
| a fixture that depends on the host's environment | make the fixture independent of it; the unit tier must also pass under `env -i` |
| a fixed deadline on real time | the fake clock; for a production timeout, the real margin a loaded host needs |

### 5. Take the package off the list

1. Delete the package's line from `internal/testpolicy/unconverted.txt`. Its files must already be gone from `realgit.txt`.
2. Lower `maxUnconverted` in `internal/testpolicy/policy_test.go` in the same commit, so the list can only shrink.
3. Run `go test ./internal/testpolicy/`. It must pass with no violation lines for the package.
4. Run `grep -c 'testpolicy:allow' internal/<pkg>/*_test.go`. It should total 0.
5. Measure the tiers:

```bash
go test -count=1 -cover ./internal/<pkg>/                    # unit coverage
go test -tags integration -count=1 ./internal/<pkg>/...   # target 60 s or less
```

A package that meets every rule leaves `unconverted.txt` even if it still uses more than the converted-package budget (10 s of user CPU in the budget runner that `make tier-check` runs; see [The time budget](#the-time-budget)). In that case, list it in `internal/testpolicy/overbudget.txt` as `<package> <bead-id>`, where the bead tracks getting it under budget, and raise `maxOverBudget` to match. The budget runner does not fail a package on that list. Instead it prints the package's user CPU, system and wall time, and its bead, under "over budget (tracked)" on every run. TestPolicy rejects these entries:
- one with a missing or malformed bead id;
- one for a package that breaks a rule;
- one for a package also in `unconverted.txt`;
- one that is not a Go package in this repo;
- a duplicate;
- more entries than `maxOverBudget` allows.

`overbudget.txt` only shrinks, like `unconverted.txt`: when the package fits the budget, delete its line and lower `maxOverBudget`.

Coverage may drop by no more than 2 points; justify any larger drop in the MR. `internal/tmux` went from 65.6% (the old suite, with real tmux) to 71.1% for the unit tier alone.

## One bead, one MR

Each package conversion is one child bead of the rewrite epic and one MR. Do not bundle two packages, and do not bundle unrelated fixes; a bug found during conversion is part of that package's MR (step 3).

## MR commit-body format

The last commit of the MR carries the summary in its body. Commit messages never carry a Co-Authored-By trailer or tool attribution.

```text
docs|<pkg>: <subject>

Buckets: T:<n> L:<n> R:<n> D:<n> (of <n> original tests)

Deleted:
- TestName: reason
- TestName: reason

Production bugs fixed:
- <hash> <subject>: <one line on cause and evidence>

Coverage: <before>% (old suite) -> <after>% (unit tier), <after>% (both tiers)
Timing: unit tier <n> s, integration <n> s
Flakes resolved: <test>: <cause> -> <fix>
```

## Proofs that run only by hand

No automated tier sets these variables, so these tests skip in the gate, the
tier sweep and post-land. A green sweep says nothing about them. Commands run
from the repository root.

| Proof | Command | Last run on record |
|-------|---------|--------------------|
| bd gateway reads a real bd workspace (`internal/bdgateway`) | `BD_PROOF_BEAD=<bead> BEADS_DOLT_SERVER_HOST=<host> BEADS_DOLT_SERVER_PORT=<port> BD_PROOF_REQUIRE=1 go test -tags integration ./internal/bdgateway -count=1 -v` | 2026-11-13, the workspace proof only, passed |
| tracker reads the same real data as bd (`internal/beads/trackerclient`) | `TRACKER_DIFF_BEADS_DIR=<dir> TRACKER_DIFF_URL=<url> TRACKER_DIFF_TOKEN_FILE=<file> go test -tags integration ./internal/beads/trackerclient -count=1 -v` | none found |
| wrapper runs gt in the daemon pod (`cmd/gt-wrap`) | `WRAP_TEST_CLUSTER=1 KUBECONFIG=<kubeconfig> go test -tags integration ./cmd/gt-wrap -count=1 -v` | none found |
| kubernetes target reaches the daemon pod (`internal/gtwrap`) | `GT_TEST_K8S=1 KUBECONFIG=<kubeconfig> go test -tags integration ./internal/gtwrap -count=1 -v` | none found |
| town metrics extract over a live town (`internal/metrics`) | `TOWN_METRICS_TOWN=<town root> go test -tags integration ./internal/metrics -count=1 -v` | none found |

A person who runs one writes the date and result into its row.
