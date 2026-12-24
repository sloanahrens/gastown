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

// afterRun calls run, then writes the stored violations after run's output, and returns run's code.
func afterRun(run func() int, s *findingStore, w io.Writer) int {
	code := run()
	s.mu.Lock()
	defer s.mu.Unlock()
	writeFindings(w, s.vs)
	return code
}
