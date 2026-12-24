package testpolicy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

// The stages of gate-test's old red-on-base check (gt-kelgqa), as the Makefile wrote them before
// gt-2x1etm, with each recipe line's continuation backslash removed. The pin test refuses this
// form now that the check starts beside the unit tier.
const (
	gateRedbaseErrbranch = `if [ $$eb -ne 0 ]; then echo "gate: FAILED at errbranch" >&2; exit 1; fi;`
	gateRedbaseGuard     = `rb=0; if [ $$go_rc -eq 0 ] && [ $$vet_rc -eq 0 ] && [ $$eb -eq 0 ]; then t0=$$(date +%s); go run ./internal/presubmit/cmd/redbase -base $(PRESUBMIT_BASE) || rb=$$?;`
	gateRedbaseSeconds   = `echo "gate: check redbase $$(( $$(date +%s) - t0 ))s" >&2; fi;`
	gateRedbaseExit      = `if [ $$rb -ne 0 ]; then echo "gate: FAILED at redbase" >&2; exit 1; fi;`
	gateRedbaseRun       = `go run ./internal/presubmit/cmd/redbase -base $(PRESUBMIT_BASE)`
	gateRedbaseVerdict   = `go run ./internal/testpolicy/cmd/gateverdict -unit $$go_rc -vet $$vet_rc -wall $$wall`
	gateVerdictCall      = `go run ./internal/testpolicy/cmd/gateverdict`
)

// The beside form starts redbase in the background beside the unit tier. The background job times
// redbase itself and prints the duration before it exits, so the duration is not the gate's. The
// recipe waits for the job after the error-branch check, and exits on its failure only when the
// unit tier and vet passed.
const (
	gateRedbaseBesideStart = `{ ( rb0=$$(date +%s); nice -n 19 go run ./internal/presubmit/cmd/redbase -base $(PRESUBMIT_BASE); rc=$$?;`
	gateRedbaseBesideEcho  = `echo "gate: check redbase $$(( $$(date +%s) - rb0 ))s" >&2;`
	gateRedbaseBesideEnd   = `exit $$rc ) & rbpid=$$!; } >"$$rbout" 2>&1;`
	gateRedbaseBesideJob   = gateRedbaseBesideStart + " " + gateRedbaseBesideEcho + " " + gateRedbaseBesideEnd
	gateRedbaseBesideWait  = `rb=0; wait $$rbpid || rb=$$?;`
	gateRedbaseBesideGuard = `if [ $$go_rc -eq 0 ] && [ $$vet_rc -eq 0 ] && [ $$rb -ne 0 ]; then`
	gateRedbaseBesideFail  = `echo "gate: FAILED at redbase" >&2; exit 1; fi;`
	gateRedbaseBesideExit  = gateRedbaseBesideGuard + " " + gateRedbaseBesideFail
	gateRedbaseBesideReap  = `trap 'if [ -n "$$rbpid" ]; then wait $$rbpid 2>/dev/null; fi; rm -f "$$rbout"' EXIT;`
)

// gateRedbaseRecipe is a gate-test recipe whose lines are the given stages, in order, joined as
// the Makefile joins them.
func gateRedbaseRecipe(lines ...string) string {
	return "gate-test:\n\t" + strings.Join(lines, " \\\n\t") + "\n"
}

// gateRedbaseProblem returns why makefile's gate-test recipe does not start the red-on-base check
// beside the unit tier and wait for it after the error-branch check, before the verdict, or "".
// The old form, which ran the check after the unit tier, the vet and the error-branch check, is
// refused (gt-2x1etm). A failed earlier stage keeps its own verdict and ignores redbase's; a
// redbase failure prints the FAILED line and exits non-zero.
func gateRedbaseProblem(makefile string) string {
	m := gateRecipe.FindStringSubmatch(makefile)
	if m == nil {
		return "the Makefile has no gate-test recipe"
	}
	sh := strings.Join(strings.Fields(gateContinued.ReplaceAllString(gateComment.ReplaceAllString(m[1], ""), " ")), " ")
	if !strings.Contains(sh, gateRedbaseRun) {
		return "gate-test does not run the red-on-base check"
	}
	if !strings.Contains(sh, gateRedbaseBesideStart) {
		return "the red-on-base check does not start beside the unit tier"
	}
	if !strings.Contains(sh, gateRedbaseBesideJob) {
		return "the red-on-base duration is not timed and printed inside the background job"
	}
	if strings.Count(sh, gateRedbaseBesideEcho) != 1 {
		return "the red-on-base duration is printed more than once"
	}
	return gateRedbaseBesideProblem(sh)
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
	if !strings.Contains(sh, gateRedbaseBesideReap) {
		return "the red-on-base job is not waited for and its output removed on every exit"
	}
	return ""
}

// gateRedbaseBesideValid is a beside-form gate-test recipe that passes.
func gateRedbaseBesideValid() string {
	return gateRedbaseRecipe(gateRedbaseBesideJob, gateRedbaseBesideReap, gateRedbaseErrbranch, gateRedbaseBesideWait, gateRedbaseBesideExit, gateRedbaseVerdict)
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

// TestGateRedbaseBesideMakefileIsNewForm accepts the Makefile's beside-form recipe and refuses a
// recipe with no red-on-base check and the old form, which ran it after the unit tier, the vet and
// the error-branch check (gt-2x1etm).
func TestGateRedbaseBesideMakefileIsNewForm(t *testing.T) {
	t.Parallel()
	const (
		noRecipe = "the Makefile has no gate-test recipe"
		noRun    = "gate-test does not run the red-on-base check"
		oldForm  = "the red-on-base check does not start beside the unit tier"
	)
	for _, tc := range []struct{ name, want, makefile string }{
		{"the Makefile", "", string(readMakefile(t))},
		{"no recipe", noRecipe, "all:\n\t@true\n"},
		{"no redbase run", noRun, gateRedbaseRecipe(gateRedbaseErrbranch, gateRedbaseBesideWait, gateRedbaseBesideExit, gateRedbaseVerdict)},
		{"the old form", oldForm, gateRedbaseRecipe(gateRedbaseErrbranch, gateRedbaseGuard+" "+gateRedbaseSeconds, gateRedbaseExit, gateRedbaseVerdict)},
	} {
		if got := gateRedbaseProblem(tc.makefile); got != tc.want {
			t.Errorf("%s: gateRedbaseProblem = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestGateRedbaseBesideMakefileRefusesNoWait refuses a beside-form recipe that does not wait for its job.
func TestGateRedbaseBesideMakefileRefusesNoWait(t *testing.T) {
	t.Parallel()
	const noWait = "the background red-on-base check is never waited for"
	valid := gateRedbaseBesideValid()
	for _, tc := range []struct{ name, makefile string }{
		{"no wait", strings.Replace(valid, gateRedbaseBesideWait, "", 1)},
		{"wait names another job", strings.Replace(valid, gateRedbaseBesideWait, "rb=0; wait $$pid || rb=$$?;", 1)},
	} {
		if got := gateRedbaseProblem(tc.makefile); got != noWait {
			t.Errorf("%s: gateRedbaseProblem = %q, want %q", tc.name, got, noWait)
		}
	}
}

// TestGateRedbaseBesideMakefileRefusesNoReap refuses a beside-form recipe that can exit with the
// background red-on-base job still running: no EXIT trap waits for it, or the trap waits for
// another job.
func TestGateRedbaseBesideMakefileRefusesNoReap(t *testing.T) {
	t.Parallel()
	const noReap = "the red-on-base job is not waited for and its output removed on every exit"
	valid := gateRedbaseBesideValid()
	for _, tc := range []struct{ name, makefile string }{
		{"no EXIT trap", strings.Replace(valid, gateRedbaseBesideReap, "", 1)},
		{"EXIT trap waits for another job", strings.Replace(valid, "wait $$rbpid 2>/dev/null", "wait $$pid 2>/dev/null", 1)},
	} {
		if got := gateRedbaseProblem(tc.makefile); got != noReap {
			t.Errorf("%s: gateRedbaseProblem = %q, want %q", tc.name, got, noReap)
		}
	}
}

// TestGateRedbaseBesideMakefileRefusesLateTimer refuses a recipe that prints the red-on-base duration
// after the wait, which times the whole gate and not redbase, or prints it a second time (gt-3azllg).
func TestGateRedbaseBesideMakefileRefusesLateTimer(t *testing.T) {
	t.Parallel()
	const (
		late  = "the red-on-base duration is not timed and printed inside the background job"
		twice = "the red-on-base duration is printed more than once"
	)
	for _, tc := range []struct{ name, want, makefile string }{
		{"printed after the wait", late, gateRedbaseRecipe(gateRedbaseBesideStart+" "+gateRedbaseBesideEnd, gateRedbaseBesideReap, gateRedbaseErrbranch, gateRedbaseBesideWait, gateRedbaseBesideEcho, gateRedbaseBesideExit, gateRedbaseVerdict)},
		{"a second, late echo", twice, gateRedbaseRecipe(gateRedbaseBesideJob, gateRedbaseBesideReap, gateRedbaseErrbranch, gateRedbaseBesideWait, gateRedbaseBesideEcho, gateRedbaseBesideExit, gateRedbaseVerdict)},
	} {
		if got := gateRedbaseProblem(tc.makefile); got != tc.want {
			t.Errorf("%s: gateRedbaseProblem = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestGateRedbaseBesideMakefileTimesTheJob reads the Makefile's gate-test recipe and refuses it
// unless the red-on-base duration is timed and printed once inside the background job (gt-3azllg).
func TestGateRedbaseBesideMakefileTimesTheJob(t *testing.T) {
	t.Parallel()
	if p := gateRedbaseProblem(string(readMakefile(t))); p != "" {
		t.Errorf("gate-test: %s, want the duration timed and printed once inside the job", p)
	}
}

// TestGateRedbaseBesideMakefileRefusesPass refuses a beside-form recipe whose redbase failure passes the gate.
func TestGateRedbaseBesideMakefileRefusesPass(t *testing.T) {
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

// TestGateRedbaseBesideMakefileRefusesOrder refuses redbase reported before an earlier verdict, or out of order.
func TestGateRedbaseBesideMakefileRefusesOrder(t *testing.T) {
	t.Parallel()
	const (
		early     = "the red-on-base failure is reported before an earlier stage's verdict"
		misplaced = "the red-on-base check is not between the error-branch check and the verdict"
	)
	valid := gateRedbaseBesideValid()
	for _, tc := range []struct{ name, want, makefile string }{
		{"a red unit tier reports redbase first", early, strings.Replace(valid, "[ $$go_rc -eq 0 ] && [ $$vet_rc -eq 0 ] && ", "", 1)},
		{"no error-branch check", misplaced, gateRedbaseRecipe(gateRedbaseBesideJob, gateRedbaseBesideWait, gateRedbaseBesideExit, gateRedbaseVerdict)},
		{"wait before the error-branch check", misplaced, gateRedbaseRecipe(gateRedbaseBesideJob, gateRedbaseBesideWait, gateRedbaseErrbranch, gateRedbaseBesideExit, gateRedbaseVerdict)},
		{"verdict before the wait", misplaced, gateRedbaseRecipe(gateRedbaseBesideJob, gateRedbaseErrbranch, gateRedbaseVerdict, gateRedbaseBesideWait, gateRedbaseBesideExit)},
		{"wait before the start", misplaced, gateRedbaseRecipe(gateRedbaseErrbranch, gateRedbaseBesideWait, gateRedbaseBesideJob, gateRedbaseBesideExit, gateRedbaseVerdict)},
	} {
		if got := gateRedbaseProblem(tc.makefile); got != tc.want {
			t.Errorf("%s: gateRedbaseProblem = %q, want %q", tc.name, got, tc.want)
		}
	}
}
