package testpolicy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

// The machinecheck job's pieces, as the gate-test recipe writes them.
const (
	gateMCStart   = `gtdir=$$(mktemp -d)`
	gateMCBuild   = `GOFLAGS="$(GOFLAGS) -p=2" $(CPU_CLASS) make --no-print-directory build BUILD_DIR="$$gtdir" >/dev/null`
	gateMCCheck   = `go run ./cmd/machinecheck -gt "$$gtdir/$(BINARY)"`
	gateMCSeconds = `echo "gate: check machinecheck $$(( $$(date +%s) - mc0 ))s" >&2`
	gateMCRemove  = `rm -rf "$$gtdir"`
	gateMCWait    = `wait $$mcpid || mc_rc=$$?; cat "$$mcout" >&2;`
	gateMCReap    = `wait $$mcpid 2>/dev/null`
	gateMCGuard   = `if [ $$go_rc -eq 0 ] && [ $$vet_rc -eq 0 ] && [ $$mc_rc -ne 0 ]; then echo "gate: FAILED at machinecheck" >&2; exit 1; fi;`
)

// gateMachinecheckLines drops the recipe's comment lines, joins its backslash
// continuations, and returns one entry per shell line.
func gateMachinecheckLines(recipe string) []string {
	joined := gateContinued.ReplaceAllString(gateComment.ReplaceAllString(recipe, ""), "")
	var lines []string
	for _, l := range strings.Split(joined, "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

// gateMachinecheckProblem returns why makefile's gate-test recipe does not run
// the machine-readable stdout check as a background job in the unit tier's
// line: building gt into a temp dir with GOFLAGS held to -p=2, removing the
// dir on every path, printing its seconds line whatever its outcome, and
// being waited for and printed before the verdict, with a failure naming
// machinecheck only when the unit tier and vet passed, or "".
func gateMachinecheckProblem(makefile string) string {
	m := gateRecipe.FindStringSubmatch(makefile)
	if m == nil {
		return "the Makefile has no gate-test recipe"
	}
	lines := gateMachinecheckLines(m[1])
	unit := -1
	for i, l := range lines {
		if strings.Contains(l, "go test -p $$q -timeout 20m ./...") {
			unit = i
			break
		}
	}
	if unit < 0 {
		return "the gate-test recipe does not run the unit tier"
	}
	line := lines[unit]
	for _, want := range []string{gateMCStart, gateMCBuild, gateMCCheck, gateMCSeconds, `>"$$mcout" 2>&1`, `& mcpid=$$!;`} {
		if !strings.Contains(line, want) {
			return "the unit tier's line does not start the machinecheck job with: " + want
		}
	}
	if strings.Index(line, gateMCStart) > strings.Index(line, gateMCBuild) || strings.Index(line, gateMCBuild) > strings.Index(line, gateMCCheck) {
		return "the machinecheck job does not build gt into the temp dir before the check"
	}
	if !strings.Contains(line, gateMCRemove) || strings.Index(line, gateMCRemove) < strings.Index(line, gateMCCheck) || strings.Index(line, gateMCRemove) > strings.Index(line, gateMCSeconds) {
		return "the temp dir is not removed before the machinecheck job's seconds line"
	}
	if !strings.Contains(line, "exit $$rc ) & mcpid=$$!;") {
		return "the machinecheck job does not exit with its status"
	}
	sh := strings.Join(strings.Fields(gateContinued.ReplaceAllString(gateComment.ReplaceAllString(m[1], ""), " ")), " ")
	if !strings.Contains(sh, gateMCWait) {
		return "the machinecheck job is not waited for and its output printed before the verdict"
	}
	if !strings.Contains(sh, gateMCReap) || !strings.Contains(sh, `rm -f "$$rbout" "$$mcout"`) {
		return "the EXIT trap does not wait for the machinecheck job and remove its output file"
	}
	if !strings.Contains(sh, gateMCGuard) {
		return "a failed machinecheck is not named only when the unit tier and vet passed"
	}
	verdict := strings.Index(sh, "cmd/gateverdict")
	if verdict < 0 || strings.Index(sh, gateMCWait) > verdict || strings.Index(sh, gateMCGuard) > verdict {
		return "the machinecheck job is waited for or reported after the verdict"
	}
	return ""
}

// TestGateMachinecheck holds the Makefile's gate-test recipe to gateMachinecheckProblem's rule.
func TestGateMachinecheck(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join(modroot.Root(t), "Makefile"))
	if err != nil {
		t.Fatalf("read the Makefile: %v", err)
	}
	if p := gateMachinecheckProblem(string(data)); p != "" {
		t.Fatalf("gate-test: %s\n%s", p, data)
	}
}

// TestGateMachinecheckRejects edits the real Makefile text one way per row and
// asserts the checker reaches that row's own refusal.
func TestGateMachinecheckRejects(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join(modroot.Root(t), "Makefile"))
	if err != nil {
		t.Fatalf("read the Makefile: %v", err)
	}
	makefile := string(data)
	const (
		noRecipe = "the Makefile has no gate-test recipe"
		noUnit   = "the gate-test recipe does not run the unit tier"
		noStart  = "the unit tier's line does not start the machinecheck job with: " + gateMCStart
		noBuild  = "the unit tier's line does not start the machinecheck job with: " + gateMCBuild
		noCheck  = "the unit tier's line does not start the machinecheck job with: " + gateMCCheck
		noSecs   = "the unit tier's line does not start the machinecheck job with: " + gateMCSeconds
		order    = "the machinecheck job does not build gt into the temp dir before the check"
		noRemove = "the temp dir is not removed before the machinecheck job's seconds line"
		noExit   = "the machinecheck job does not exit with its status"
		noWait   = "the machinecheck job is not waited for and its output printed before the verdict"
		noReap   = "the EXIT trap does not wait for the machinecheck job and remove its output file"
		guard    = "a failed machinecheck is not named only when the unit tier and vet passed"
		late     = "the machinecheck job is waited for or reported after the verdict"
	)
	buildBlock := "\t" + gateMCBuild + ` || rc=1; \` + "\n\t" + `[ $$rc -eq 0 ] && { ` + gateMCCheck + ` || rc=1; }; \` + "\n"
	swappedBlock := "\t" + `[ $$rc -eq 0 ] && { ` + gateMCCheck + ` || rc=1; }; \` + "\n\t" + gateMCBuild + ` || rc=1; \` + "\n"
	for _, tc := range []struct{ name, old, new, want string }{
		{"no gate-test recipe", "gate-test:\n\t@old=$$(umask)", "gate-test-renamed:\n\t@old=$$(umask)", noRecipe},
		{"no unit tier", "go test -p $$q -timeout 20m ./...", "go test -timeout 20m ./...", noUnit},
		{"job on its own line", " && rm -f \"$$lintout\"' EXIT; \\\n", " && rm -f \"$$lintout\"' EXIT;\n", noStart},
		{"no -p=2 on the build", `GOFLAGS="$(GOFLAGS) -p=2" `, `GOFLAGS="$(GOFLAGS)" `, noBuild},
		{"no check", gateMCCheck, `go run ./cmd/other`, noCheck},
		{"no seconds line", gateMCSeconds, "echo done >&2", noSecs},
		{"check before build", buildBlock, swappedBlock, order},
		{"passing path keeps the dir", `rm -rf "$$gtdir"; fi;`, `fi;`, noRemove},
		{"refusal exits zero", "exit $$rc ) & mcpid=$$!;", "exit 0 ) & mcpid=$$!;", noExit},
		{"no wait and print", "mc_rc=0; wait $$mcpid || mc_rc=$$?; cat \"$$mcout\" >&2; rm -f \"$$mcout\";", "mc_rc=0; rm -f \"$$mcout\";", noWait},
		{"trap does not reap the job", "if [ -n \"$$mcpid\" ]; then wait $$mcpid 2>/dev/null; fi; ", "", noReap},
		{"failure not gated on tier and vet", "if [ $$go_rc -eq 0 ] && [ $$vet_rc -eq 0 ] && [ $$mc_rc -ne 0 ]; then", "if [ $$mc_rc -ne 0 ]; then", guard},
		{"verdict before the wait", "& mcpid=$$!; } >\"$$mcout\" 2>&1;", "& mcpid=$$!; } >\"$$mcout\" 2>&1; echo ./internal/testpolicy/cmd/gateverdict;", late},
	} {
		if !strings.Contains(makefile, tc.old) {
			t.Errorf("%s: the Makefile no longer holds %q", tc.name, tc.old)
			continue
		}
		if got := gateMachinecheckProblem(strings.Replace(makefile, tc.old, tc.new, 1)); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
