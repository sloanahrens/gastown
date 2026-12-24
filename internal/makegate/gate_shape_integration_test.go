//go:build integration

package makegate

import (
	"regexp"
	"strings"
	"testing"
)

// The Makefile's gate dry-run shape: one test per case, each pinning one fact
// about `make -n gate`, `make -n lint` or `make -n tier-check`, and each
// comment naming the mutation that turns the test red.

// cachedUnitTierViolations are the recipe shapes that take gate's unit tier off
// go test's result cache; the budget runner's -exec wrapper reran every package
// on every landing (gt-s1vff).
var cachedUnitTierViolations = []struct {
	name  string
	match func(string) bool
}{
	{"the budget runner's -exec", func(s string) bool { return strings.Contains(s, "cmd/budget") }},
	{"-count=1 or -exec", regexp.MustCompile(`-count[= ]1|-exec`).MatchString},
	{"the retired slow tier", regexp.MustCompile(`-slow( |=)|slow\.txt`).MatchString},
}

// TestIntegrationGateDryRunExitsZero checks "make -n gate exits 0".
// Mutation: a syntax error in gate's recipe, or a $(error ...) in one, makes
// make -n exit non-zero.
func TestIntegrationGateDryRunExitsZero(t *testing.T) {
	if out, err := RealMake(repoRoot(t))("gate"); err != nil {
		t.Fatalf("make -n gate: %v\n%s", err, out)
	}
}

// TestIntegrationGateRecipesDoNotRecurseThroughMake checks "gate, test-slow,
// test-integration and test recipes do not recurse through $(MAKE), so -n runs
// nothing".
// Mutation: add a `$(MAKE) -C ...` recipe line to gate; make would run it even
// under -n.
func TestIntegrationGateRecipesDoNotRecurseThroughMake(t *testing.T) {
	text := makefileText(t, repoRoot(t))
	for _, target := range []string{"gate", "test-slow", "test-integration"} {
		if !hasTargetLine(text, target) {
			t.Fatalf("the Makefile has no %s: target, so there is no recipe shape to pin", target)
		}
	}
	if got := recipesRecursingThroughMake(text); len(got) > 0 {
		t.Fatalf("gate-shape recipes recurse through $(MAKE), which make runs even under -n: %q", got)
	}
}

// TestIntegrationGateRunsLintThenBuildThenUnitTier checks "gate runs lint, then
// go build ./..., then the cached unit tier".
// Mutation: swap gate's prerequisites to `gate-test gate-lint`, and lint runs
// after the build.
func TestIntegrationGateRunsLintThenBuildThenUnitTier(t *testing.T) {
	out := dryGate(t, RealMake(repoRoot(t)))
	lint := lineOf(out, "golangci-lint run")
	build := lineOf(out, "go build ./...")
	unit := lineOf(out, unitTierLine)
	if lint == 0 || build == 0 || unit == 0 || lint >= build || build >= unit {
		t.Fatalf("gate's stages are out of order (lint=%d build=%d unit=%d), want lint < build < unit\n%s", lint, build, unit, out)
	}
}

// TestIntegrationGateSetsTheUmaskFirst checks "gate-test sets umask 022, and
// prints the one it replaced, before its first go command". Mutation: drop the
// umask and a CI job container's open umask reaches the unit tier (gt-nmd2xg).
func TestIntegrationGateSetsTheUmaskFirst(t *testing.T) {
	out := dryGate(t, RealMake(repoRoot(t)))
	if umask, build := lineOf(out, "umask 022"), lineOf(out, "go build ./... ||"); umask == 0 || umask >= build {
		t.Fatalf("gate-test's umask is at line %d and its first go command at %d, want the umask first\n%s", umask, build, out)
	}
	if !strings.Contains(out, "gate: umask was") || !strings.Contains(out, "running under 0022") {
		t.Fatalf("gate-test does not print the umask it replaced\n%s", out)
	}
}

// TestIntegrationGateLeavesShellTestsToTestSlow checks "gate leaves the shell
// tests (the shelltier runner) to test-slow".
// Mutation: add the shelltier runner to gate's recipe, and every landing runs
// the shell tests too.
func TestIntegrationGateLeavesShellTestsToTestSlow(t *testing.T) {
	out := dryGate(t, RealMake(repoRoot(t)))
	if line := lineOf(out, "internal/shelltier/cmd/shelltier"); line != 0 {
		t.Fatalf("gate runs the shelltier runner at line %d; the shell tests belong to test-slow\n%s", line, out)
	}
}

// TestIntegrationGateUnitTierRunsThroughTheCache checks "gate runs the unit tier
// over every package through the test cache (no budget -exec, no -count=1)".
// Mutation: route the unit tier through cmd/budget, add -count=1, or name a
// slow list, and go test's result cache no longer serves a landing.
func TestIntegrationGateUnitTierRunsThroughTheCache(t *testing.T) {
	out := dryGate(t, RealMake(repoRoot(t)))
	if !strings.Contains(out, unitTierLine) {
		t.Fatalf("gate does not run the unit tier over every package\n%s", out)
	}
	for _, bad := range cachedUnitTierViolations {
		if bad.match(out) {
			t.Fatalf("gate's unit tier carries %s, so the result cache no longer serves it\n%s", bad.name, out)
		}
	}
}

// TestIntegrationGateUnitTierStripsTheLinkedBinaries checks "gate's unit tier
// links its test binaries with -ldflags='-s -w', and the flag is not one the
// result cache is defeated by".
// Mutation: drop the -ldflags pair from the unit tier's go test line, and the
// largest test links write their symbol table and DWARF again (gt-oorsoj).
func TestIntegrationGateUnitTierStripsTheLinkedBinaries(t *testing.T) {
	const strip = "-ldflags='-s -w'"
	out := dryGate(t, RealMake(repoRoot(t)))
	n := lineOf(out, unitTierLine)
	if n == 0 {
		t.Fatalf("gate does not run the unit tier over every package\n%s", out)
	}
	unit := strings.Split(out, "\n")[n-1]
	if !strings.Contains(unit, strip) {
		t.Fatalf("gate's unit tier line does not carry %s, so its test binaries keep their symbols and DWARF\n%s", strip, out)
	}
	for _, bad := range cachedUnitTierViolations {
		if bad.match(unit) {
			t.Fatalf("gate's unit tier carries %s, so the result cache no longer serves it\n%s", bad.name, out)
		}
	}
}

// unitTierLine is gate's one unit-tier go test, as `make -n gate` prints it.
const unitTierLine = "GOMAXPROCS=$q GT_TEST_DOCKER=0 go test -p $q -timeout 20m ./..."

// quotaCommand is the command whose output the unit tier's parallelism is
// (gt-g9fnsa).
const quotaCommand = "go run ./internal/testpolicy/cmd/cpuquota"

// TestIntegrationGateTakesTheUnitTierWidthFromTheCPUQuota checks "gate computes
// the CPU quota once, before the unit tier, and the unit tier takes GOMAXPROCS
// and -p from it, with GOMAXPROCS on no other line".
// Mutation: drop the cpuquota run, run it once per knob, drop either knob, or
// give the nested-module tier a quota of its own (gt-g9fnsa).
func TestIntegrationGateTakesTheUnitTierWidthFromTheCPUQuota(t *testing.T) {
	out := dryGate(t, RealMake(repoRoot(t)))
	if n := strings.Count(out, quotaCommand); n != 1 {
		t.Fatalf("gate runs %s on %d lines, want once\n%s", quotaCommand, n, out)
	}
	if q, unit := lineOf(out, "q=$("+quotaCommand+")"), lineOf(out, unitTierLine); q == 0 || unit == 0 || q >= unit {
		t.Fatalf("gate's quota is at line %d and the unit tier at %d, want the quota computed first\n%s", q, unit, out)
	}
	if n := strings.Count(out, "GOMAXPROCS=$q"); n != 1 {
		t.Fatalf("GOMAXPROCS=$q appears on %d lines, want only the unit tier's\n%s", n, out)
	}
}

// TestIntegrationGateOnlyWarnsOnWallTime checks "gate only warns on wall time;
// make tier-check runs the unit tier with -strict-wall and no lint or build".
// Mutation: add -strict-wall to gate's unit tier, and a loaded host refuses a
// landing (gt-z7qtk); drop it from tier-check, and drift is never caught.
func TestIntegrationGateOnlyWarnsOnWallTime(t *testing.T) {
	m := RealMake(repoRoot(t))
	out := dryGate(t, m)
	if strings.Contains(out, "-strict-wall") {
		t.Fatalf("gate carries -strict-wall, so a loaded host would refuse a landing\n%s", out)
	}
	tout, err := m("tier-check")
	if err != nil {
		t.Fatalf("make -n tier-check: %v\n%s", err, tout)
	}
	if !strings.Contains(tout, "cmd/budget -fast-tier -strict-wall -- -timeout 20m ./...") {
		t.Fatalf("make tier-check does not run the unit tier through cmd/budget with -strict-wall\n%s", tout)
	}
	if regexp.MustCompile(`golangci-lint|go build|slot +run`).MatchString(tout) {
		t.Fatalf("make tier-check carries lint, build or the container slot, which it does not own\n%s", tout)
	}
}

// TestIntegrationGatePrintsItsWallTime checks "gate prints its wall time": its
// last line is gateverdict's over both stage statuses and the wall.
// Mutation: delete that line or one of its -unit, -vet or -wall arguments, and
// the landing log loses the wall or the vet's verdict (gt-w3aby).
func TestIntegrationGatePrintsItsWallTime(t *testing.T) {
	out := dryGate(t, RealMake(repoRoot(t)))
	if !strings.Contains(out, "gateverdict -unit $go_rc -vet $vet_rc -wall $wall") {
		t.Fatalf("gate's final line is not the gateverdict verdict over both stage statuses and the wall\n%s", out)
	}
}

// TestIntegrationGateRunsTheIntegrationVet checks "gate runs the integration
// vet, then prints its verdict".
// Mutation: delete the integrationvet line, and an integration-tagged file that
// stops compiling reaches the tier sweep (gt-w3aby, gt-0h1w5j).
func TestIntegrationGateRunsTheIntegrationVet(t *testing.T) {
	out := dryGate(t, RealMake(repoRoot(t)))
	vet := lineOf(out, "go run ./internal/testpolicy/cmd/integrationvet")
	verdict := lineOf(out, "go run ./internal/testpolicy/cmd/gateverdict")
	if vet == 0 || vet >= verdict {
		t.Fatalf("gate's integration vet is at line %d and its verdict at line %d, want the vet first\n%s", vet, verdict, out)
	}
}

// rootLintLockWait is plain make lint's root lint line, matched from the line
// start: the nested-module loop carries its own copy of the retry wrapper, so
// a substring match would keep passing after the root lint lost its retry.
var rootLintLockWait = regexp.MustCompile(`(?m)^bash scripts/lint-lock-wait\.sh 600 golangci-lint run --timeout=5m`)

// TestIntegrationGateLintWaitsOnTheLock checks "gate's lint waits on the lint
// lock; plain make lint retries a contended lint for LINT_LOCK_WAIT".
// Mutation: drop the target-specific --allow-serial-runners from both gate and
// gate-lint, and two worktrees' gates fail instead of waiting their turn
// (gt-uoppq); take the root lint line off scripts/lint-lock-wait.sh, and a
// contended root lint is not retried.
func TestIntegrationGateLintWaitsOnTheLock(t *testing.T) {
	m := RealMake(repoRoot(t))
	out := dryGate(t, m)
	if !strings.Contains(out, "golangci-lint run --timeout=5m --allow-serial-runners") {
		t.Fatalf("gate's lint does not wait on the module lock (no --allow-serial-runners)\n%s", out)
	}
	lout, err := m("lint")
	if err != nil {
		t.Fatalf("make -n lint: %v\n%s", err, lout)
	}
	if strings.Contains(lout, "--allow-serial-runners") {
		t.Fatalf("plain make lint carries --allow-serial-runners; it should retry a contended lint instead\n%s", lout)
	}
	if !rootLintLockWait.MatchString(lout) {
		t.Fatalf("plain make lint's root line does not retry a contended lint through scripts/lint-lock-wait.sh\n%s", lout)
	}
}

// TestIntegrationGateNeverTakesTheSlot checks "gate never takes the container-gate
// slot".
// Mutation: wrap gate's unit tier in `gt slot run`, and the gate competes with
// the pool it must never hold.
func TestIntegrationGateNeverTakesTheSlot(t *testing.T) {
	out := dryGate(t, RealMake(repoRoot(t)))
	if slot := regexp.MustCompile(`slot +run`).FindString(out); slot != "" {
		t.Fatalf("gate takes the container-gate slot (%q)\n%s", slot, out)
	}
}

// TestIntegrationGateListsTheSlowTests checks "gate's tierwall run lists each
// test of 5s or more under its package (-slow-tests)".
// Mutation: drop -slow-tests from gate's tierwall line, and the gate log stops
// naming the slow tests (gt-vijwck).
func TestIntegrationGateListsTheSlowTests(t *testing.T) {
	out := dryGate(t, RealMake(repoRoot(t)))
	if !strings.Contains(out, "cmd/tierwall -slow-tests") {
		t.Fatalf("gate's tierwall run does not pass -slow-tests, so the gate log does not list the slow tests\n%s", out)
	}
}

// TestIntegrationGateProbesTheHostBeforeTheBackgroundJobs checks "gate probes
// the host before redbase, integrationvet and go test start; a failed probe
// never changes the verdict". Mutation: move or unguard it.
func TestIntegrationGateProbesTheHostBeforeTheBackgroundJobs(t *testing.T) {
	out := dryGate(t, RealMake(repoRoot(t)))
	probe := lineOf(out, "cmd/tierwall -probe")
	redbase := lineOf(out, "nice -n 19 go run ./internal/presubmit/cmd/redbase")
	vet := lineOf(out, "cmd/integrationvet & vet=")
	unit := lineOf(out, unitTierLine)
	if probe == 0 || redbase == 0 || vet == 0 || unit == 0 || probe >= redbase || probe >= vet || probe >= unit {
		t.Fatalf("gate's host probe is at line %d, redbase at %d, integrationvet at %d and the unit tier at %d, want the probe first\n%s", probe, redbase, vet, unit, out)
	}
	if line := strings.Split(out, "\n")[probe-1]; !strings.Contains(line, `|| echo "tierwall: host: at=start probe failed"`) {
		t.Fatalf("gate's host probe is not guarded by the failed-probe marker: %q", line)
	}
}
