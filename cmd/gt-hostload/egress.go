package main

import (
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/hostload"
)

// appendEgress dials each address in order, each bounded at 5 seconds, and
// appends one egress line to dir. A failed dial is recorded on its line and
// does not stop the dials after it. On failure it returns the step to name.
func appendEgress(dial func(timeout time.Duration, addr string) (time.Duration, error), dir string, t time.Time, addrs []string) (string, error) {
	results := make([]hostload.EgressResult, 0, len(addrs))
	for _, addr := range addrs {
		took, err := dial(5*time.Second, addr)
		results = append(results, hostload.EgressResult{Addr: addr, Took: took, Err: err})
	}
	if err := hostload.Append(filepath.Join(dir, "egress"), t, hostload.EgressLine(t, results)); err != nil {
		return "egress append", err
	}
	return "", nil
}
