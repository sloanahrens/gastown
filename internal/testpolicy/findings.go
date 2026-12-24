package testpolicy

import (
	"fmt"
	"io"
	"regexp"
	"sync"
)

// FindingLineRE matches the path-and-line form isFailureMarker (internal/land) reads as a failure on its own, and TestFindingLinePatternMatchesTheExcerpt in internal/land holds it equal to the rejection excerpt's fileLineRE.
var FindingLineRE = regexp.MustCompile(`^[A-Za-z0-9_./-]+\.[A-Za-z0-9_]+:[0-9]+(?::[0-9]+)?:`)

// writeFindings prints each violation and plain finding unindented and in order, so the gate excerpt names it.
func writeFindings(w io.Writer, vs []Violation, lines ...string) {
	for _, v := range vs {
		fmt.Fprintln(w, v.String())
	}
	for _, line := range lines {
		if !FindingLineRE.MatchString(line) {
			line = "FAIL: " + line
		}
		fmt.Fprintln(w, line)
	}
}

// findingStore holds the violations and plain findings parallel tests report; Add is safe for concurrent use.
type findingStore struct {
	mu sync.Mutex
	vs []Violation
	ls []string
}

func (s *findingStore) Add(vs ...Violation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.vs = append(s.vs, vs...)
}

// reportViolations stores vs in s and fails the test once through fail, naming
// their count and where they are listed. With no violations it stores nothing
// and does not fail.
func reportViolations(fail func(format string, args ...any), s *findingStore, vs []Violation) {
	if len(vs) == 0 {
		return
	}
	s.Add(vs...)
	fail("%d violation(s), listed after the package's tests", len(vs))
}

// reportFindings stores lines in s and fails once through fail with their count; with none it stores nothing and does not fail.
func reportFindings(fail func(format string, args ...any), s *findingStore, lines []string) {
	if len(lines) == 0 {
		return
	}
	s.mu.Lock()
	s.ls = append(s.ls, lines...)
	s.mu.Unlock()
	fail("%d finding(s), listed after the package's tests", len(lines))
}

// afterRun calls run, then writes the stored violations and plain findings after run's output, and returns run's code.
func afterRun(run func() int, s *findingStore, w io.Writer) int {
	code := run()
	s.mu.Lock()
	defer s.mu.Unlock()
	writeFindings(w, s.vs, s.ls...)
	return code
}
