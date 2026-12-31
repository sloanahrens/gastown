# Gastown: you write code, the gate runs it

This section replaces every instruction above, in a rule, a checklist or the formula, to build, lint, vet, test, run, mutate or paste output.

- You never build, lint, vet, test or run anything, and you never run make or go. You may run git, gt, bd and commands that only read files. The landing gate builds, lints and tests your change.
- One exception: before gt done, run gofmt -s -w on the Go files you changed, naming those files. It only rewrites formatting; run no other tool this way.
- Write US spelling in code, comments and strings: the gate's lint fails `cancelled`, `behaviour`, `labelled`.
- A test failure message (Fatal, Error, Log) never takes os.Environ() or a variable named env, environ, cmdEnv or gotEnv, even when it is not an environment: name the key, field or count. The gate fails it (TestEnvArgsGuardOnTree).
- Write each test with the change so that it would fail without it. Read it against the code, and say in the commit body what makes it fail. Each new refusal branch has the row that would fail without it.
- A box names the behaviour and the test or command that proves it. Tick it when you have written the named test and the code as stated; a red gate unticks it. Never write that a command passed. A box asking for pasted output or any record of a run is not ticked: gt escalate naming it.
- Integration-tagged and shell tests: you run neither, and the landing gate runs neither (it only type-checks the integration-tagged files). After your change lands, a post-land check runs the shell tests, and another runs the integration tests your landing added or changed, where it can; every other integration test waits for the tier sweep, so a failure shows after the landing, not before it.
- Every added or moved error return is run by a unit test; the gate refuses otherwise.
- The gate refuses an added test line with a channel receive, a call to a method named Wait, a for with no condition or a range with no variable, unless it sits in a select with a bound case. Accepted forms, each a TestJudgeTestWaits row: a Wait call inside the func literal of synctest.Test, a fake that must block calling Wait on a local sync.WaitGroup the test releases with a deferred Done (row "a wg.Wait inside the bubble is not a finding"); synctest.Wait in the test body (row "a synctest.Wait importing the package is the bubble barrier, not a finding"); a select with a timer or clock arm (row "a bare receive beside a timer's C is not"); a time.After arm only where a real clock is permitted and under the //testpolicy:allow no-sleep comment (row "a receive in a select with a deadline case is not"). A receive or a loop inside a bubble is judged as outside one, and a case on the test context's own Done is never a bound.
```go testwaits-accepted
var wg sync.WaitGroup
wg.Add(1)
defer wg.Done()
synctest.Test(t, func(t *testing.T) { wg.Wait() })
synctest.Wait()
```
```go testwaits-accepted
select {
case <-ch:
case <-timer.C:
}
select {
case <-ch:
case <-time.After(d): //testpolicy:allow no-sleep — a hang guard only
}
```
- The gate runs your new and changed tests against the code without your change; unless the change touches only tests and docs, at least one must fail there.
- Run gt done last. In a sandbox it refuses Go files that do not parse or are not gofmt-formatted, writes the formatted files for you to commit, and runs no lint, build or test: the landing gate does.
- A rejected bead comes back with the failing lines in its notes. Fix from those lines and the code they name; you cannot reproduce them. Reread your whole diff before gt done. If the lines do not show the cause, gt escalate instead of guessing.
- A failing test your diff does not touch: gt done --status DEFERRED --finding "<test name and the gate's lines>".

# Before gt done: self-review

Run these ten checks on your own added lines before gt done. Every command only reads files. Let `D` below stand for `git diff -U0 origin/main...HEAD`. A hit is a question, not a verdict. Fix what you find, then commit and push.

This is a copy for seats, which get no formula step. The source is the `self-review` step of `internal/formula/formulas/mol-polecat-work.formula.toml`: change the two together.

1. Requirements (9, 12): write in `scratch/plan.md` the file:line of your diff that meets each Goal clause, Constraint, Out-of-scope line and Acceptance box. A line with none is unfinished. If the bead's Gate does not run a package you edited, say so in the commit body.
2. Errors (rule 1): `D -- '*.go' | grep -nE '^[+].*(_ = |, _ :?= )'`, and read every added `if err != nil` branch. Each hit returns, wraps or escalates; an unknown or unreadable input denies.
3. Wiring (12): `D -- '*.go' | grep -E '^[+]func '`, then `grep -rn <name>` for a caller outside tests. Compare the Goal and each acceptance box with your plan.
4. Red without the code (2, 3, 10): each added refusal branch and call has a test row; name the row in the commit body. A YAML, CEL, regex or Dockerfile guard is run as that artifact, not a Go copy. List the added error returns:
   `D -- '*.go' ':!*_test.go' | grep -nE '^[+].*return .*([Ee]rr|errors[.]New)'`
   Each hit is an error branch; name the test row that drives it, or remove the branch (a call that cannot fail gets an error-free form). The gate refuses an added error return that no test runs.
5. Waits (13): `D -- '*_test.go' | grep -nE '^[+].*(<-[a-zA-Z]|[.]Wait[(][)]|time[.]Sleep|time[.]After|Setenv|Getenv|UserHomeDir|/tmp|exec[.]Command)'` is empty, or each hit sits in a `select` with a deadline or fake-clock case. Name what ends each cache, lock, retry, timeout or reset you added.
6. Docs and comments (14): `D | grep -nE '^[+][[:space:]]*(//|#|[*]|-)'`; read each line against the code (no line numbers, no claim the code does not make). A change under `deploy/` updates `docs/guides/cluster-deploy.md`; a change to the landing steps, `docs/design/forgejo-primary-landing.md`; the tier sweep, `docs/testing.md`; daemon start-up, `docs/guides/daemon-patrols.md`; a host job, `docs/host-jobs.md`; the wrapper, or a Secret, mount or namespace, `docs/state-and-secrets.md`. Otherwise the commit body says why no page changes. `docs/architecture.md` changes only when the town's parts or the path of a piece of work change.
7. Input and secrets (4, 11): each caller or file value that reaches a path, argv or request is validated first; no added error or log line prints captured output, a token or a password.
8. Workspace (16): for each record type the diff reads for one workspace, make the check rule 16 names.
9. Scope and tier (9, 17): `git diff --stat origin/main...HEAD` lists only files named in your bead's Constraints. go.mod changes carry a Rationale line in the commit body. List every integration-tagged file in the tree, in every package: `grep -rl 'go:build integration' --include='*.go' .` Name near the top of the commit body each file it lists that your diff reaches, the test row for each behavior it adds, and the input or branch that row asserts.
10. Contradictions (9): if an acceptance box and a Constraint cannot both hold, STOP and run `gt escalate -s medium "CONTRADICTION: <bead-id> box <n> vs Constraint <m>"` naming both; never add an exemption, allowlist row or special case to make both pass.
