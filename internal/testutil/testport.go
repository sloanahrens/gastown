package testutil

import (
	"fmt"
	"sync/atomic"
)

// testPortFirst and testPortLast bound the test ports, below the ephemeral range.
const (
	testPortFirst = 20000
	testPortLast  = 29999
)

// reservedPort returns the next port in [first, last] that probe accepts. Callers
// share next, so calls walk and wrap the range; a rejected port is skipped, and
// after one rejection per port it errors.
func reservedPort(next *atomic.Uint32, first, last int, probe func(port int) error) (int, error) {
	size := last - first + 1
	var lastErr error
	for range size {
		port := first + int((next.Add(1)-1)%uint32(size))
		if lastErr = probe(port); lastErr == nil {
			return port, nil
		}
	}
	return 0, fmt.Errorf("no free test port in %d-%d: last probe: %w", first, last, lastErr)
}
