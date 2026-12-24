package testpolicy

import (
	"fmt"
	"io"
	"sync"
)

// writeFindings prints each violation unindented and in order, so the gate excerpt names it.
func writeFindings(w io.Writer, vs []Violation) {
	for _, v := range vs {
		fmt.Fprintln(w, v.String())
	}
}

// findingStore holds the violations parallel tests report; Add is safe for concurrent use.
type findingStore struct {
	mu sync.Mutex
	vs []Violation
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

// afterRun calls run, then writes the stored violations after run's output, and returns run's code.
func afterRun(run func() int, s *findingStore, w io.Writer) int {
	code := run()
	s.mu.Lock()
	defer s.mu.Unlock()
	writeFindings(w, s.vs)
	return code
}
