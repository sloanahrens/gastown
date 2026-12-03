package testpolicy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

// The stages of gate-test's red-on-base check (gt-kelgqa), as the Makefile
// writes them, with each recipe line's continuation backslash removed.
const (
	gateRedbaseErrbranch = `if [ $$eb -ne 0 ]; then echo "gate: FAILED at errbranch" >&2; exit 1; fi;`
	gateRedbaseGuard     = `rb=0; if [ $$go_rc -eq 0 ] && [ $$vet_rc -eq 0 ] && [ $$eb -eq 0 ]; then t0=$$(date +%s); go run ./internal/presubmit/cmd/redbase -base $(PRESUBMIT_BASE) || rb=$$?;`
	gateRedbaseSeconds   = `echo "gate: check redbase $$(( $$(date +%s) - t0 ))s" >&2; fi;`
	gateRedbaseExit      = `if [ $$rb -ne 0 ]; then echo "gate: FAILED at redbase" >&2; exit 1; fi;`
	gateRedbaseRun       = `go run ./internal/presubmit/cmd/redbase -base $(PRESUBMIT_BASE)`
	gateRedbaseVerdict   = `go run ./internal/testpolicy/cmd/gateverdict -unit $$go_rc -vet $$vet_rc -wall $$wall`
	gateVerdictCall      = `go run ./internal/testpolicy/cmd/gateverdict`
)

// The beside form starts redbase in the background beside the unit tier, waits for it after the
// error-branch check, and exits on its failure only when the unit tier and vet passed.
const (
	gateRedbaseBesideStart = `nice -n 19 go run ./internal/presubmit/cmd/redbase -base $(PRESUBMIT_BASE) & rbpid=$$!;`
	gateRedbaseBesideWait  = `rb=0; wait $$rbpid || rb=$$?;`
	gateRedbaseBesideGuard = `if [ $$go_rc -eq 0 ] && [ $$vet_rc -eq 0 ] && [ $$rb -ne 0 ]; then`
	gateRedbaseBesideFail  = `echo "gate: FAILED at redbase" >&2; exit 1; fi;`
	gateRedbaseBesideExit  = gateRedbaseBesideGuard + " " + gateRedbaseBesideFail
)

// gateRedbaseRecipe is a gate-test recipe whose lines are the given stages, in order, joined as
// the Makefile joins them.
func gateRedbaseRecipe(lines ...string) string {
	return "gate-test:\n\t" + strings.Join(lines, " \\\n\t") + "\n"
}

// gateRedbaseProblem returns why makefile's gate-test recipe does not run the red-on-base check
// after the unit tier, the vet and the error-branch check have passed, and before the verdict, or
// "". A failed earlier stage keeps its own verdict and runs no redbase, so the check is gated on
// all three. A redbase failure prints the FAILED line and exits non-zero.
func gateRedbaseProblem(makefile string) string {
	m := gateRecipe.FindStringSubmatch(makefile)
	if m == nil {
		return "the Makefile has no gate-test recipe"
	}
	sh := strings.Join(strings.Fields(gateContinued.ReplaceAllString(gateComment.ReplaceAllString(m[1], ""), " ")), " ")
	if !strings.Contains(sh, gateRedbaseRun) {
		return "gate-test does not run the red-on-base check"
	}
	if strings.Contains(sh, gateRedbaseBesideStart) {
		return gateRedbaseBesideProblem(sh)
	}
	guard := strings.Index(sh, gateRedbaseGuard)
	if guard < 0 {
		return "the red-on-base check runs when an earlier stage may have failed"
	}
	if !strings.Contains(sh, gateRedbaseSeconds) {
		return "the red-on-base check prints no gate: check redbase <seconds>s line"
	}
	exit := strings.Index(sh, gateRedbaseExit)
	if exit < 0 {
		return "the red-on-base failure does not exit non-zero with gate: FAILED at redbase"
	}
	errbranch, verdict := strings.Index(sh, gateRedbaseErrbranch), strings.Index(sh, gateVerdictCall)
	if errbranch < 0 || verdict < 0 || errbranch > guard || guard > exit || exit > verdict {
		return "the red-on-base check is not between the error-branch check and the verdict"
	}
	return ""
}

// gateRedbaseBesideProblem returns why the beside-form recipe sh does not wait for and report its
// background red-on-base check, or "".
func gateRedbaseBesideProblem(sh string) string {
	if !strings.Contains(sh, gateRedbaseBesideWait) {
		return "the background red-on-base check is never waited for"
	}
	guard := strings.Index(sh, gateRedbaseBesideGuard)
	if guard < 0 {
		return "the red-on-base failure is reported before an earlier stage's verdict"
	}
	if !strings.Contains(sh, gateRedbaseBesideFail) {
		return "the red-on-base failure does not exit non-zero with gate: FAILED at redbase"
	}
	start, errbranch := strings.Index(sh, gateRedbaseBesideStart), strings.Index(sh, gateRedbaseErrbranch)
	wait, verdict := strings.Index(sh, gateRedbaseBesideWait), strings.Index(sh, gateVerdictCall)
	if errbranch < 0 || verdict < 0 || start > wait || errbranch > wait || wait > guard || guard > verdict {
		return "the red-on-base check is not between the error-branch check and the verdict"
	}
	return ""
}

// gateRedbaseBesideValid is a beside-form gate-test recipe that passes.
func gateRedbaseBesideValid() string {
	return gateRedbaseRecipe(gateRedbaseBesideStart, gateRedbaseErrbranch, gateRedbaseBesideWait, gateRedbaseBesideExit, gateRedbaseVerdict)
}

// TestGateRedbase pins the red-on-base check in the gate-test recipe (gt-kelgqa).
func TestGateRedbase(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join(modroot.Root(t), "Makefile"))
	if err != nil {
		t.Fatalf("read the Makefile: %v", err)
	}
	if p := gateRedbaseProblem(string(data)); p != "" {
		t.Fatalf("gate-test: %s\n%s", p, data)
	}
}

// TestGateRedbaseRejects fails each refusal gateRedbaseProblem makes, each from one changed stage
// of an otherwise passing recipe, and asserts the message that refusal returns.
func TestGateRedbaseRejects(t *testing.T) {
	t.Parallel()
	mutate := func(s, old, repl string) string {
		t.Helper()
		if !strings.Contains(s, old) {
			t.Fatalf("the fixture has no %q to change", old)
		}
		return strings.Replace(s, old, repl, 1)
	}
	runLine := gateRedbaseGuard + " " + gateRedbaseSeconds
	valid := gateRedbaseRecipe(gateRedbaseErrbranch, runLine, gateRedbaseExit, gateRedbaseVerdict)
	const (
		noRecipe  = "the Makefile has no gate-test recipe"
		noRun     = "gate-test does not run the red-on-base check"
		unguarded = "the red-on-base check runs when an earlier stage may have failed"
		noSeconds = "the red-on-base check prints no gate: check redbase <seconds>s line"
		noExit    = "the red-on-base failure does not exit non-zero with gate: FAILED at redbase"
		misplaced = "the red-on-base check is not between the error-branch check and the verdict"
	)
	for _, tc := range []struct{ name, want, makefile string }{
		{"the fixture passes", "", valid},
		{"no recipe", noRecipe, "all:\n\t@true\n"},
		{"no redbase run", noRun, mutate(valid, "cmd/redbase", "cmd/other")},
		{"guard drops the unit tier", unguarded, mutate(valid, "[ $$go_rc -eq 0 ] && ", "")},
		{"guard drops the vet", unguarded, mutate(valid, "[ $$vet_rc -eq 0 ] && ", "")},
		{"guard drops the error-branch check", unguarded, mutate(valid, " && [ $$eb -eq 0 ]", "")},
		{"no seconds line", noSeconds, mutate(valid, gateRedbaseSeconds, "fi;")},
		{"seconds line names another check", noSeconds, mutate(valid, "gate: check redbase", "gate: check rb")},
		{"failure does not exit", noExit, mutate(valid, `at redbase" >&2; exit 1; fi;`, `at redbase" >&2; fi;`)},
		{"failure line names another stage", noExit, mutate(valid, `at redbase" >&2`, `at rb" >&2`)},
		{"no error-branch check before it", misplaced, gateRedbaseRecipe(runLine, gateRedbaseExit, gateRedbaseVerdict)},
		{"verdict before the redbase run", misplaced, gateRedbaseRecipe(gateRedbaseErrbranch, gateRedbaseVerdict, runLine, gateRedbaseExit)},
		{"redbase run before the error-branch check", misplaced, gateRedbaseRecipe(runLine, gateRedbaseErrbranch, gateRedbaseExit, gateRedbaseVerdict)},
		{"failure exit after the verdict", misplaced, gateRedbaseRecipe(gateRedbaseErrbranch, runLine, gateRedbaseVerdict, gateRedbaseExit)},
	} {
		if got := gateRedbaseProblem(tc.makefile); got != tc.want {
			t.Errorf("%s: gateRedbaseProblem = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestGateRedbaseBesideAcceptsBothForms accepts the present recipe and the beside-form recipe.
func TestGateRedbaseBesideAcceptsBothForms(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, makefile string }{
		{"the present recipe", gateRedbaseRecipe(gateRedbaseErrbranch, gateRedbaseGuard+" "+gateRedbaseSeconds, gateRedbaseExit, gateRedbaseVerdict)},
		{"the beside-form recipe", gateRedbaseBesideValid()},
	} {
		if got := gateRedbaseProblem(tc.makefile); got != "" {
			t.Errorf("%s: gateRedbaseProblem = %q, want accepted", tc.name, got)
		}
	}
}

// TestGateRedbaseBesideRefusesNoWait refuses a beside-form recipe that does not wait for its job.
func TestGateRedbaseBesideRefusesNoWait(t *testing.T) {
	t.Parallel()
	const noWait = "the background red-on-base check is never waited for"
	valid := gateRedbaseBesideValid()
	for _, tc := range []struct{ name, makefile string }{
		{"no wait", strings.Replace(valid, gateRedbaseBesideWait, "", 1)},
		{"wait names another job", strings.Replace(valid, "wait $$rbpid", "wait $$pid", 1)},
	} {
		if got := gateRedbaseProblem(tc.makefile); got != noWait {
			t.Errorf("%s: gateRedbaseProblem = %q, want %q", tc.name, got, noWait)
		}
	}
}

// TestGateRedbaseBesideRefusesPass refuses a beside-form recipe whose redbase failure passes the gate.
func TestGateRedbaseBesideRefusesPass(t *testing.T) {
	t.Parallel()
	const noExit = "the red-on-base failure does not exit non-zero with gate: FAILED at redbase"
	valid := gateRedbaseBesideValid()
	for _, tc := range []struct{ name, makefile string }{
		{"failure does not exit", strings.Replace(valid, `at redbase" >&2; exit 1; fi;`, `at redbase" >&2; fi;`, 1)},
		{"failure line names another stage", strings.Replace(valid, `at redbase" >&2`, `at rb" >&2`, 1)},
	} {
		if got := gateRedbaseProblem(tc.makefile); got != noExit {
			t.Errorf("%s: gateRedbaseProblem = %q, want %q", tc.name, got, noExit)
		}
	}
}

// TestGateRedbaseBesideRefusesOrder refuses redbase reported before an earlier verdict, or out of order.
func TestGateRedbaseBesideRefusesOrder(t *testing.T) {
	t.Parallel()
	const (
		early     = "the red-on-base failure is reported before an earlier stage's verdict"
		misplaced = "the red-on-base check is not between the error-branch check and the verdict"
	)
	valid := gateRedbaseBesideValid()
	for _, tc := range []struct{ name, want, makefile string }{
		{"a red unit tier reports redbase first", early, strings.Replace(valid, "[ $$go_rc -eq 0 ] && [ $$vet_rc -eq 0 ] && ", "", 1)},
		{"no error-branch check", misplaced, gateRedbaseRecipe(gateRedbaseBesideStart, gateRedbaseBesideWait, gateRedbaseBesideExit, gateRedbaseVerdict)},
		{"wait before the error-branch check", misplaced, gateRedbaseRecipe(gateRedbaseBesideStart, gateRedbaseBesideWait, gateRedbaseErrbranch, gateRedbaseBesideExit, gateRedbaseVerdict)},
		{"verdict before the wait", misplaced, gateRedbaseRecipe(gateRedbaseBesideStart, gateRedbaseErrbranch, gateRedbaseVerdict, gateRedbaseBesideWait, gateRedbaseBesideExit)},
		{"wait before the start", misplaced, gateRedbaseRecipe(gateRedbaseErrbranch, gateRedbaseBesideWait, gateRedbaseBesideStart, gateRedbaseBesideExit, gateRedbaseVerdict)},
	} {
		if got := gateRedbaseProblem(tc.makefile); got != tc.want {
			t.Errorf("%s: gateRedbaseProblem = %q, want %q", tc.name, got, tc.want)
		}
	}
}
