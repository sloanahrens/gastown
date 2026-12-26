package testutil

import (
	"errors"
	"slices"
	"sync/atomic"
	"testing"
)

var errPortBusy = errors.New("address already in use")

// TestReservedPortWalksAndWraps: calls sharing one counter walk the range and wrap from last to first.
func TestReservedPortWalksAndWraps(t *testing.T) {
	t.Parallel()
	var next atomic.Uint32
	var got []int
	for range 4 {
		port, err := reservedPort(&next, 10, 12, func(int) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, port)
	}
	if want := []int{10, 11, 12, 10}; !slices.Equal(got, want) {
		t.Errorf("ports = %v, want %v", got, want)
	}
}

// TestReservedPortSkipsBusyPort: a port the probe reports in use is passed over for the next one.
func TestReservedPortSkipsBusyPort(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		busy int
		want []int
	}{{10, []int{11}}, {11, []int{10, 12, 10}}} {
		var next atomic.Uint32
		probe := func(port int) error {
			if port == tt.busy {
				return errPortBusy
			}
			return nil
		}
		var got []int
		for i := 0; i < len(tt.want); i++ {
			port, err := reservedPort(&next, 10, 12, probe)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, port)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("busy %d: ports = %v, want %v", tt.busy, got, tt.want)
		}
	}
}

// TestReservedPortRefusesEveryPort: a probe that refuses every port runs once per port, then the error names the range and wraps the probe error.
func TestReservedPortRefusesEveryPort(t *testing.T) {
	t.Parallel()
	var next atomic.Uint32
	probes := 0
	probe := func(int) error {
		probes++
		return errPortBusy
	}
	_, err := reservedPort(&next, 10, 12, probe)
	const wantMsg = "no free test port in 10-12: last probe: address already in use"
	if err == nil || err.Error() != wantMsg || !errors.Is(err, errPortBusy) {
		t.Errorf("error = %v, want %q wrapping the probe error", err, wantMsg)
	}
	if probes != 3 {
		t.Errorf("probe ran %d times, want 3", probes)
	}
}

// TestReservedPortRangeIsBelowEphemeral: the range sits above 1024 and below the ephemeral range at 32768.
func TestReservedPortRangeIsBelowEphemeral(t *testing.T) {
	t.Parallel()
	if testPortFirst <= 1024 || testPortLast >= 32768 || testPortFirst > testPortLast {
		t.Errorf("range %d-%d, want inside (1024, 32768)", testPortFirst, testPortLast)
	}
}
