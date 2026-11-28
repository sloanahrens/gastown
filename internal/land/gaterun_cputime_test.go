package land

import (
	"reflect"
	"testing"
)

// TestGateRunCPUTime pins that the tierwall cpu time line, which the tierwall
// cmd prints just before the cpus line, leaves the parser's reading of that
// cpus line and the tierwall report untouched: a log carrying it parses to the
// same GateRun as the same log without it.
func TestGateRunCPUTime(t *testing.T) {
	t.Parallel()
	report := "2026-11-19T10:02:30Z tierwall: example.test/a 12.5s\r\n" +
		"2026-11-19T10:02:30Z tierwall: tier 29.3s bar 90s OK\r\n"
	cpus := "2026-11-19T10:02:30Z tierwall: cpus: NumCPU=16 GOMAXPROCS=12 cgroup=max 100000\r\n"
	cpuTime := "2026-11-19T10:02:30Z tierwall: cpu time: user_s=12 system_s=3 throttled_s=0\r\n"

	got := ParseGateRunLog(report + cpuTime + cpus)
	want := ParseGateRunLog(report + cpus)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ParseGateRunLog() with the cpu time line = %+v, want the same as without it: %+v", got, want)
	}
	if got.Cgroup == "" {
		t.Errorf("Cgroup = %q, want the cgroup the cpus line carries", got.Cgroup)
	}
	if len(got.Packages) != 1 {
		t.Errorf("Packages = %+v, want the one package line read", got.Packages)
	}
}
