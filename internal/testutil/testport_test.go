package testutil

import (
	"errors"
	"fmt"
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

// TestProcessStartPort: pids one apart start 100 ports apart, a pid always starts at the same port, and the last block ends at testPortLast.
func TestProcessStartPort(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ pid, want int }{{200, testPortFirst}, {201, testPortFirst + 100}, {200, testPortFirst}, {199, testPortLast - 99}} {
		if got := processStartPort(tt.pid); got != tt.want {
			t.Errorf("processStartPort(%d) = %d, want %d", tt.pid, got, tt.want)
		}
	}
}

type recordingTB struct {
	testing.TB
	fatals []string
}

func (r *recordingTB) Helper() {}

func (r *recordingTB) Fatalf(format string, args ...any) {
	r.fatals = append(r.fatals, fmt.Sprintf(format, args...))
}

// TestMustReservePort: an accepting probe returns its port with no Fatalf; a probe that refuses every port gives one Fatalf naming the range, and 0.
func TestMustReservePort(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		probe      func(int) error
		want       int
		wantFatals []string
	}{
		{func(int) error { return nil }, testPortFirst, nil},
		{func(int) error { return errPortBusy }, 0, []string{"ReservedPort: no free test port in 20000-29999: last probe: address already in use"}},
	} {
		var next atomic.Uint32
		tb := &recordingTB{}
		if got := mustReservePort(tb, &next, tt.probe); got != tt.want {
			t.Errorf("port = %d, want %d", got, tt.want)
		}
		if !slices.Equal(tb.fatals, tt.wantFatals) {
			t.Errorf("Fatalf calls = %q, want %q", tb.fatals, tt.wantFatals)
		}
	}
}

// TestProbeListenRefusesInvalidPort: a port outside 0 to 65535 is refused before any socket is bound, so probeListen returns the error.
func TestProbeListenRefusesInvalidPort(t *testing.T) {
	t.Parallel()
	if err := probeListen(70000); err == nil {
		t.Error("probeListen(70000) = nil, want an error for a port outside 0 to 65535")
	}
}
