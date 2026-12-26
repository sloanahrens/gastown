package testutil

import (
	"fmt"
	"net"
	"os"
	"sync/atomic"
	"testing"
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

// processStartPort returns the first port of the block a pid starts at: 100 blocks of 100 ports.
func processStartPort(pid int) int {
	return testPortFirst + (pid%100)*100
}

// portNext is the counter ReservedPort walks, started at this process's block so shards do not collide.
var portNext atomic.Uint32

func init() {
	portNext.Store(uint32(processStartPort(os.Getpid()) - testPortFirst)) //nolint:gosec // G115: 0 to 9900 for a pid >= 0
}

// mustReservePort returns reservedPort's port over the test range, or fails the test.
func mustReservePort(t testing.TB, next *atomic.Uint32, probe func(port int) error) int {
	t.Helper()
	port, err := reservedPort(next, testPortFirst, testPortLast, probe)
	if err != nil {
		t.Fatalf("ReservedPort: %v", err)
		return 0
	}
	return port
}

// ReservedPort returns a free port for an integration test. The port was free when probed, not reserved.
func ReservedPort(t testing.TB) int { return mustReservePort(t, &portNext, probeListen) }

// probeListen accepts port when 127.0.0.1 can bind it, then releases it.
func probeListen(port int) error {
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err == nil {
		err = l.Close()
	}
	return err
}
