package specdispatch

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// testPolicyWarnText names the directories a bead edits and what a new test must avoid.
const testPolicyWarnText = "Constraints edit a Go file in %s; say in Constraints: tests here are excused by name and a new one is not, so it must reach no subprocess, executable file, network server (httptest included), sleep or go build; do not copy an older test's helper, take the command or call as a func value and fake it"

// testPolicyWarnings returns the one WARN line for a Go file in an ExemptByName package, unless Constraints say "excused".
func testPolicyWarnings(constraints string, tree *TargetTree) []string {
	if tree == nil || strings.Contains(constraints, "excused") {
		return nil
	}
	var dirs []string
	for _, p := range constraintFilePaths(constraints) {
		dir := path.Dir(p)
		if strings.HasSuffix(p, ".go") && tree.ExemptByName[dir] && !referenceOnly(constraints, p) && !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	if len(dirs) == 0 {
		return nil
	}
	return []string{fmt.Sprintf(testPolicyWarnText, strings.Join(dirs, ", "))}
}
