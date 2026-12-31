package land

import "strings"

// FailedTest is one test a failed gate run's job log named; a later pass fills OnBase and
// FileChanged by comparing the run with the branch base.
type FailedTest struct {
	Pkg         string `json:"pkg"`
	Test        string `json:"test"`
	OnBase      string `json:"on_base,omitempty"`
	FileChanged string `json:"file_changed,omitempty"`
}

// What a failed gate run's record says about the failing tests its job log named.
const (
	FailedTestsNamed         = "named"
	FailedTestsNoneNamed     = "none_named"
	FailedTestsLogUnreadable = "log_unreadable"
)

// failedTestsKept is how many failed tests a row keeps: the first in log order.
const failedTestsKept = 20

// failedTestsFromLog reads the candidate job log's failing tests, keeping the first
// failedTestsKept and counting the rest. A build, vet or lint failure names none: none_named.
func failedTestsFromLog(log string) (tests []FailedTest, dropped int, read string) {
	parsed := ParseTestFailures(strings.Join(logLines(log), "\n"))
	if len(parsed) == 0 {
		return nil, 0, FailedTestsNoneNamed
	}
	if len(parsed) > failedTestsKept {
		dropped = len(parsed) - failedTestsKept
		parsed = parsed[:failedTestsKept]
	}
	tests = make([]FailedTest, len(parsed))
	for i, f := range parsed {
		tests[i] = FailedTest{Pkg: gateRunText(f.Package), Test: gateRunText(f.Test)}
	}
	return tests, dropped, FailedTestsNamed
}
