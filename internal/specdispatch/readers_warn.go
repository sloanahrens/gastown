package specdispatch

import (
	"fmt"
	"strings"
)

const (
	// readersWarnMax is the most readers one WARN line names.
	readersWarnMax = 5
	// readerWarnText is the WARN line an edited non-Go file gets when a test
	// the Constraints do not name reads it.
	readerWarnText = "%s is read by %s: name each in Constraints and put its test in the Gate, or say it does not read the part being edited"
)

// readerWarnings returns one WARN line per editable non-Go path of the
// Constraints whose test readers the Constraints do not name, read at the
// target ref. It is advice: a reader that only mentions the path is a false
// positive the filer clears by naming it.
func readerWarnings(constraints string, tree *TargetTree) []string {
	if tree == nil || tree.Err != "" || tree.ReadersOf == nil {
		return nil
	}
	var out []string
	for _, p := range constraintFilePaths(constraints) {
		if strings.HasSuffix(p, ".go") || referenceOnly(constraints, p) {
			continue
		}
		var tests []string
		for _, r := range tree.ReadersOf(p) {
			if readerIsTest(r) && !strings.Contains(constraints, r) {
				tests = append(tests, r)
			}
		}
		if len(tests) > readersWarnMax {
			tests = tests[:readersWarnMax]
		}
		if len(tests) > 0 {
			out = append(out, fmt.Sprintf(readerWarnText, p, strings.Join(tests, ", ")))
		}
	}
	return out
}

// readerIsTest reports whether path is a Go, TypeScript, JavaScript or Python
// test file, or a file under a tests/ directory.
func readerIsTest(path string) bool {
	for _, suffix := range []string{"_test.go", ".test.ts", ".test.js", "_test.py"} {
		if strings.HasSuffix(path, suffix) {
			return true
		}
	}
	for _, seg := range strings.Split(path, "/") {
		if seg == "tests" {
			return true
		}
	}
	return false
}
