//go:build integration

package makegate

import (
	"fmt"
	"strings"
	"testing"
)

// The presubmit, interrupt and test-slow cases: one test per case in lines 882
// to 925 of the retired makefile-gate shell test (deleted by gt-u560q.28). Each runs the real recipe (the gate,
// presubmit, test-slow or test-integration) in a scratch checkout against stub
// go, golangci-lint, exec-tax preflight and shell-tests, so a stage's exit
// status is seen without building, linting or testing the checkout under test.
//
// The checkout is a Sandbox repository holding the checkout under test's
// Makefile, a tracker module and the docker package list, in a two-commit
// history whose second commit changes the tracker module. The presubmit cases
// need both a base the module differs from (the first commit) and a base it
// does not (HEAD), so they build that history themselves and never read the
// depth or the first commit of the clone the tests run in.
//
// Each test is named after its shell case and its comment names the mutation
// that turns it red. The integration-vet cases (gt-edlvvt) have no shell case:
// the scratch checkout's second commit changes a .go file, so they pin the
// vet's guarded call and its exit status against it; the vet's place in the
// recipe is pinned against the checkout's Makefile source instead (gt-digv4n).
// The make calls are processes, so this file is integration tier
// (docs/standards/test-engineering.md, rule 2).

// presubmitRecipe returns the recipe of the Makefile's `presubmit: lint` rule:
// the tab-indented lines after the rule line, up to the first line that is
// neither tab-indented nor blank. The ordering case reads this source instead
// of a dry run, because make runs a recipe line that holds $(MAKE) even under
// -n and presubmit has one, so `make -n presubmit` builds and tests the
// checkout (gt-digv4n).
func presubmitRecipe(makefile string) (string, error) {
	lines := strings.Split(makefile, "\n")
	for i, line := range lines {
		if strings.TrimRight(line, " \t") != "presubmit: lint" {
			continue
		}
		var recipe []string
		for _, r := range lines[i+1:] {
			if !strings.HasPrefix(r, "\t") && strings.TrimSpace(r) != "" {
				break
			}
			recipe = append(recipe, r)
		}
		return strings.Join(recipe, "\n"), nil
	}
	return "", fmt.Errorf("the Makefile has no `presubmit: lint` rule: the ordering case has no recipe to read")
}

// gateStubGoInterrupt is the gate family's go stub with the interrupt path the
// shell fixture's stub carries, built from gateStubGo's own pieces (its call
// log, module marker, quota answer and failure switch) rather than copied. The
// quota answer matters: the gate refuses an empty or non-numeric one
// (gt-i84ty4), so without it the gate and test-slow cases run through
// newGateScratch stop at cpuquota. The unit tier's `go test` (the one carrying
// -timeout 20m) under STUB_GO_INTERRUPT logs `go test interrupt`, signals its
// parent recipe shell, and then blocks reading a fifo it opens read-write; any
// other go test, such as the background lint job's guardlint run, exits 0. A
// gate whose trap stops the suite kills the stub before the read times out, so
// no `survived` call is logged; the read is bash's own timer and starts no
// child, which would outlive the stub and hold the run's pipe open.
const gateStubGoInterrupt = "#!/bin/bash\n" + gateStubHead + gateStubGoPlusCPUQuota + `if [ "$1" = test ] && [ -n "${STUB_GO_INTERRUPT:-}" ]; then
	case " $* " in
	*" -timeout 20m "*) ;;
	*) exit 0 ;;
	esac
	echo "go test interrupt" >>"$STUB_LOG"
	fifo="$STUB_LOG.fifo"
	[ -p "$fifo" ] || mkfifo "$fifo"
	if exec 3<>"$fifo"; then
		kill -TERM "$PPID"
		read -r -t 20 -u 3 _
	fi
	echo "go test survived the interrupt" >>"$STUB_LOG"
fi
` + gateStubGoPlusVetAndVerdict + gateStubTail

// gateStubShellTestsFail is the shell-tests stub: it logs its call and fails
// when STUB_SHELL_FAIL is set, as the shell fixture's stub does.
const gateStubShellTestsFail = `#!/bin/sh
echo "shell-tests" >>"$STUB_LOG"
[ -n "${STUB_SHELL_FAIL:-}" ] && exit 1
exit 0
`

// gateScratch is the checkout these cases run make in. first is the commit the
// tracker module differs from; HEAD is the commit it does not.
type gateScratch struct {
	*GateSandbox
	first string
}

// newGateScratch makes the scratch checkout. The two commits share the
// checkout under test's Makefile, so every case runs the real recipes; the
// tracker module and the docker package list are what those recipes read from
// the tree, and the second commit changes the module so presubmit has a base
// to compare against.
func newGateScratch(t *testing.T) *gateScratch {
	t.Helper()
	g := newGateSandbox(t)
	g.writeStub("go", gateStubGoInterrupt)
	g.writeStub("shell-tests", gateStubShellTestsFail)
	dir := g.Checkout("scratch")
	g.repo = dir
	first := g.Commit(dir, "first", gateScratchFiles(t))
	g.Commit(dir, "second", map[string]string{"tracker/changed.go": "package tracker\n"})
	return &gateScratch{GateSandbox: g, first: first}
}

// TestIntegrationPresubmitChangedTrackerModuleTestsFail checks "presubmit: a
// changed tracker module whose tests fail fails presubmit".
// Mutation: drop presubmit's TESTED_MODULES loop, and the changed module's
// suite never runs (no `go test in tracker` call); replace the loop's
// `|| { echo "presubmit: FAILED at tests ($$m)"; exit 1; }` guard with `||
// true`, and the gate exits 0 on the failing suite.
func TestIntegrationPresubmitChangedTrackerModuleTestsFail(t *testing.T) {
	s := newGateScratch(t)
	r := s.runTarget("presubmit", []string{"-o", "lint"},
		"PRESUBMIT_BASE="+s.first, "STUB_GO_FAIL=test", "STUB_GO_FAIL_DIR=tracker")

	if r.Code == 0 {
		t.Fatalf("presubmit exited 0 with failing tracker tests\nstdout:\n%s\nstderr:\n%s\ncalls:\n%s", r.Stdout, r.Stderr, r.callLog())
	}
	if !strings.Contains(r.Stderr, "presubmit: FAILED at tests (tracker)") {
		t.Fatalf("presubmit did not name the failing module\nstderr:\n%s", r.Stderr)
	}
	if !r.hasCall("go test in tracker") {
		t.Fatalf("the failing tracker suite never ran\ncalls:\n%s", r.callLog())
	}
}

// TestIntegrationPresubmitUnchangedTrackerModuleNotTested checks "presubmit: an
// unchanged tracker module is not tested".
// Mutation: drop the `git diff --quiet $(PRESUBMIT_BASE)...HEAD -- "$$m"` test
// from presubmit's loop (test every module), and the unchanged module's suite
// runs: STUB_GO_FAIL=test makes it fail, so presubmit exits non-zero and logs
// `go test in tracker`.
func TestIntegrationPresubmitUnchangedTrackerModuleNotTested(t *testing.T) {
	s := newGateScratch(t)
	r := s.runTarget("presubmit", []string{"-o", "lint"},
		"PRESUBMIT_BASE=HEAD", "STUB_GO_FAIL=test", "STUB_GO_FAIL_DIR=tracker")

	if r.Code != 0 {
		t.Fatalf("presubmit exited %d with an unchanged tracker module, want 0\nstdout:\n%s\nstderr:\n%s\ncalls:\n%s", r.Code, r.Stdout, r.Stderr, r.callLog())
	}
	if r.hasCall("go test in tracker") {
		t.Fatalf("presubmit tested a tracker module the branch did not change\ncalls:\n%s", r.callLog())
	}
}

// TestIntegrationPresubmitRunsTheIntegrationVet checks that presubmit runs the
// integration vet after the build and before the tests, and only when the
// branch changed a Go file.
// Mutation: delete the presubmit recipe line that runs
// ./internal/testpolicy/cmd/integrationvet, and the order and vet cases go red;
// move it below the changed-package tests, and the order case fails; drop its
// `git diff --quiet ... -- '*.go'` guard, and the unchanged case runs the vet.
func TestIntegrationPresubmitRunsTheIntegrationVet(t *testing.T) {
	t.Run("after the build and before the tests", func(t *testing.T) {
		recipe, err := presubmitRecipe(makefileText(t, repoRoot(t)))
		if err != nil {
			t.Fatal(err)
		}
		build := lineOf(recipe, "go build ./... ||")
		vet := lineOf(recipe, "go run ./internal/testpolicy/cmd/integrationvet")
		tests := lineOf(recipe, "go test -timeout 10m -coverprofile=")
		if build == 0 || vet == 0 || tests == 0 || build >= vet || vet >= tests {
			t.Fatalf("presubmit's build is at line %d, its integration vet at %d and its tests at %d, want build < vet < tests\n%s", build, vet, tests, recipe)
		}
	})

	t.Run("a Makefile with no presubmit: lint rule", func(t *testing.T) {
		recipe, err := presubmitRecipe("presubmit:\n\techo hi\n")
		if err == nil {
			t.Fatalf("presubmitRecipe returned %q for a Makefile with no `presubmit: lint` rule, want an error naming the rule", recipe)
		}
		if !strings.Contains(err.Error(), "presubmit: lint") {
			t.Fatalf("the error does not name the missing `presubmit: lint` rule: %v", err)
		}
	})

	t.Run("only when a Go file changed", func(t *testing.T) {
		s := newGateScratch(t)
		changed := s.runTarget("presubmit", []string{"-o", "lint"}, "PRESUBMIT_BASE="+s.first)
		if changed.Code != 0 {
			t.Fatalf("presubmit exited %d on a branch that changed a Go file, want 0\nstdout:\n%s\nstderr:\n%s\ncalls:\n%s", changed.Code, changed.Stdout, changed.Stderr, changed.callLog())
		}
		if !changed.hasCall("integrationvet") {
			t.Fatalf("presubmit did not run the integration vet on a branch that changed a Go file\ncalls:\n%s", changed.callLog())
		}
		unchanged := s.runTarget("presubmit", []string{"-o", "lint"}, "PRESUBMIT_BASE=HEAD")
		if unchanged.Code != 0 {
			t.Fatalf("presubmit exited %d on a branch that changed no Go file, want 0\nstdout:\n%s\nstderr:\n%s\ncalls:\n%s", unchanged.Code, unchanged.Stdout, unchanged.Stderr, unchanged.callLog())
		}
		if unchanged.hasCall("integrationvet") {
			t.Fatalf("presubmit ran the integration vet on a branch that changed no Go file\ncalls:\n%s", unchanged.callLog())
		}
	})
}

// TestIntegrationPresubmitRunsTheIntegrationVetFailsTheTarget checks that a
// failing integration vet makes presubmit print its stage line and exit
// non-zero.
// Mutation: replace the vet line's `|| { echo "presubmit: FAILED at integration
// vet"; exit 1; }` guard with `|| true`, and presubmit exits 0 on a failing vet.
func TestIntegrationPresubmitRunsTheIntegrationVetFailsTheTarget(t *testing.T) {
	s := newGateScratch(t)
	r := s.runTarget("presubmit", []string{"-o", "lint"}, "PRESUBMIT_BASE="+s.first, "STUB_VET_FAIL=1")

	if r.Code == 0 {
		t.Fatalf("presubmit exited 0 with a failing integration vet\nstdout:\n%s\nstderr:\n%s\ncalls:\n%s", r.Stdout, r.Stderr, r.callLog())
	}
	if !strings.Contains(r.Stderr, "presubmit: FAILED at integration vet") {
		t.Fatalf("presubmit did not name the failed integration vet\nstderr:\n%s", r.Stderr)
	}
	if !r.hasCall("integrationvet") {
		t.Fatalf("the vet stub never ran, so this case asserts nothing\ncalls:\n%s", r.callLog())
	}
}

// TestIntegrationPresubmitListsIntegrationRefs checks that presubmit runs the
// integration refs list, and that the list is advisory: the line carries the
// guard that prints the WARNING and lets presubmit continue when the command
// fails.
// Mutation: delete the presubmit recipe line that runs
// ./internal/presubmit/cmd/integrationrefs, and the recipe has no such line, so
// the presence check goes red; remove the line's `|| echo "presubmit: WARNING:
// the integration refs list could not be read; ..." >&2` guard, and the
// advisory check goes red, since a failing command would then fail presubmit.
func TestIntegrationPresubmitListsIntegrationRefs(t *testing.T) {
	recipe, err := presubmitRecipe(makefileText(t, repoRoot(t)))
	if err != nil {
		t.Fatal(err)
	}
	const run = "go run ./internal/presubmit/cmd/integrationrefs -base $(PRESUBMIT_BASE)"
	if lineOf(recipe, run) == 0 {
		t.Fatalf("presubmit does not run the integration refs list (%s)\n%s", run, recipe)
	}
	const advisory = run + ` || echo "presubmit: WARNING: the integration refs list could not be read; it is advisory and presubmit continues" >&2`
	if lineOf(recipe, advisory) == 0 {
		t.Fatalf("the integration refs list is not advisory: its line has no WARNING guard, so a failing command fails presubmit\nwant the line to contain %s\n%s", advisory, recipe)
	}
}

// TestIntegrationTestIntegrationFailingTrackerTestFailsTheTarget checks
// "test-integration: a failing tracker integration test fails the target and
// names the module".
// Mutation: replace test-integration's tracker loop guard
// `|| { echo "test-integration: FAILED in $$m"; exit 1; }` with `|| true`, and
// the failing module's suite is ignored: the target exits 0 and names no
// module.
func TestIntegrationTestIntegrationFailingTrackerTestFailsTheTarget(t *testing.T) {
	s := newGateScratch(t)
	r := s.runTarget("test-integration", []string{"-o", "lint"},
		"STUB_GO_FAIL=test", "STUB_GO_FAIL_DIR=tracker")

	if r.Code == 0 {
		t.Fatalf("test-integration exited 0 with a failing tracker suite\nstdout:\n%s\nstderr:\n%s\ncalls:\n%s", r.Stdout, r.Stderr, r.callLog())
	}
	if !strings.Contains(r.Stderr, "test-integration: FAILED in tracker") {
		t.Fatalf("test-integration did not name the failing module\nstderr:\n%s", r.Stderr)
	}
	if !r.hasCall("go test in tracker") {
		t.Fatalf("the tracker integration suite never ran\ncalls:\n%s", r.callLog())
	}
}

// TestIntegrationInterruptedGateStopsTheRunningSuite checks "interrupted gate:
// non-zero, and the trap stopped the running suite".
// Mutation: drop the trap from gate-test's unit tier, and the interrupted suite
// survives: the stub's `go test survived the interrupt` call lands in the log.
func TestIntegrationInterruptedGateStopsTheRunningSuite(t *testing.T) {
	s := newGateScratch(t)
	r := s.runTarget("gate", []string{"-o", "lint"}, "STUB_GO_INTERRUPT=1")

	if r.Code == 0 {
		t.Fatalf("the interrupted gate exited 0\nstdout:\n%s\nstderr:\n%s\ncalls:\n%s", r.Stdout, r.Stderr, r.callLog())
	}
	if strings.Contains(r.Stderr, "gate: PASSED") {
		t.Fatalf("the interrupted gate printed PASSED\nstderr:\n%s", r.Stderr)
	}
	if !r.hasCall("go test interrupt") {
		t.Fatalf("the suite never reached the interrupt path, so this case asserts nothing\ncalls:\n%s", r.callLog())
	}
	if anyCallHolds(r, "survived") {
		t.Fatalf("the running suite survived the interrupt\ncalls:\n%s", r.callLog())
	}
}

// TestIntegrationTestSlowGreenStubs checks "test-slow green stubs: exit 0, the
// Go suite and the shell tests ran with GT_TEST_DOCKER=0".
// Mutation: drop GT_TEST_DOCKER=0 from the gate's unit tier, and that suite
// runs with the inherited 1 (`go test GT_TEST_DOCKER=1` in the log, even though
// the tracker module's suite still carries 0); drop the shell-tests line from
// test-slow, and no `shell-tests` call appears; drop the target's PASSED echo,
// and no `test-slow: PASSED` line is printed.
func TestIntegrationTestSlowGreenStubs(t *testing.T) {
	s := newGateScratch(t)
	r := s.runTarget("test-slow", []string{"-o", "lint"})

	if r.Code != 0 {
		t.Fatalf("test-slow exited %d on green stubs, want 0\nstdout:\n%s\nstderr:\n%s\ncalls:\n%s", r.Code, r.Stdout, r.Stderr, r.callLog())
	}
	if !r.hasCall("go test GT_TEST_DOCKER=0") {
		t.Fatalf("the unit tier did not run with the container opt-in off\ncalls:\n%s", r.callLog())
	}
	if anyCallHolds(r, "go test GT_TEST_DOCKER=1") {
		t.Fatalf("a Go suite ran with the inherited container opt-in on\ncalls:\n%s", r.callLog())
	}
	if !r.hasCall("shell-tests") {
		t.Fatalf("test-slow did not run the shell tests\ncalls:\n%s", r.callLog())
	}
	if !gateWallLine.MatchString(r.Stderr) {
		t.Fatalf("the gate printed no `gate: PASSED in <n>s wall` line\nstderr:\n%s", r.Stderr)
	}
	if !strings.Contains(r.Stderr, "test-slow: PASSED") {
		t.Fatalf("test-slow did not print its PASSED line\nstderr:\n%s", r.Stderr)
	}
}

// TestIntegrationTestSlowGoSuiteFails checks "test-slow Go suite fails:
// non-zero, the gate names the Go half".
// Mutation: make gate-test's `$$go_rc -ne 0` branch never run (`if false`), and
// the failing suite falls through to `gate: PASSED`: test-slow runs its shell
// tests and prints `test-slow: PASSED`.
func TestIntegrationTestSlowGoSuiteFails(t *testing.T) {
	s := newGateScratch(t)
	r := s.runTarget("test-slow", []string{"-o", "lint"}, "STUB_GO_FAIL=test")

	if r.Code == 0 {
		t.Fatalf("test-slow exited 0 with a failing Go suite\nstdout:\n%s\nstderr:\n%s\ncalls:\n%s", r.Stdout, r.Stderr, r.callLog())
	}
	if !strings.Contains(r.Stderr, "gate: FAILED at unit tier (Go suite") {
		t.Fatalf("the gate did not name the Go half\nstderr:\n%s", r.Stderr)
	}
	if strings.Contains(r.Stderr, "test-slow: PASSED") {
		t.Fatalf("test-slow printed PASSED despite the failing Go suite\nstderr:\n%s", r.Stderr)
	}
}

// TestIntegrationTestSlowShellTestsFail checks "test-slow shell tests fail:
// non-zero, names the shell tests".
// Mutation: replace test-slow's
// `GT_TEST_DOCKER=0 $(SHELL_TESTS) || { echo "test-slow: FAILED at shell
// tests"; exit 1; }` guard with `|| true`, and the failing shell tests are
// ignored: the target exits 0 and prints `test-slow: PASSED`.
func TestIntegrationTestSlowShellTestsFail(t *testing.T) {
	s := newGateScratch(t)
	r := s.runTarget("test-slow", []string{"-o", "lint"}, "STUB_SHELL_FAIL=1")

	if r.Code == 0 {
		t.Fatalf("test-slow exited 0 with failing shell tests\nstdout:\n%s\nstderr:\n%s\ncalls:\n%s", r.Stdout, r.Stderr, r.callLog())
	}
	if !strings.Contains(r.Stderr, "test-slow: FAILED at shell tests") {
		t.Fatalf("test-slow did not name the shell tests\nstderr:\n%s", r.Stderr)
	}
}
