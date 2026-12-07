# Contributing to Gas Town

Before building or running tests, read [AGENTS.md](AGENTS.md) for the make targets. Before writing a test that can reach town state, read the rest of this page.

## Hermetic test harness

Tests run from worktrees inside a live town, and must never touch it: no databases on the production Dolt server, no events or files in the town. The header comment of `internal/testutil/hermetic.go` says what the harness changes. A package whose tests can reach town state (beads, Dolt, `gt` or `bd` subprocesses) runs under it, and `TestHermeticHarnessEnforced` fails the build otherwise:

```go
func TestMain(m *testing.M) {
	os.Exit(testutil.HermeticMain(m)) // add testutil.WithDolt() for an eager Dolt container
}
```

For one test use `testutil`'s `HermeticTest(t)` or `ScratchTown(t)`. A package that needs setup around `m.Run()` uses `StartHermetic` and `Finish`, as `internal/daemon/testmain_test.go` does.

## Integration test guards

Integration tests carry the `integration` build tag. Pick the guard by what the test needs:

| Need | Guard in `internal/testutil` |
|---|---|
| A Dolt server | `RequireDoltContainer(t)`, which skips unless `GT_TEST_DOCKER=1` |
| A server where the code creates its own named databases | `LeaseScratchDoltContainer(t)`; a parallel test uses `LeaseScratchDoltContainerEnv` |
| A live town directory tree | `RequireTownEnv(t)` |
| A temporary town the test builds itself | none |
