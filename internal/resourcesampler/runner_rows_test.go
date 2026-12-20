package resourcesampler

import (
	"reflect"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/workspaceid"
)

func runnerRowWant(component string, interval float64, cpuPct *float64, mem int64) Row {
	return Row{V: SchemaVersion, TS: "2026-12-12T00:56:07Z", IntervalS: interval, Source: "k8s", Class: "ci",
		Component: component, Name: "dep", CPUPct: cpuPct, MemBytes: mem, Workspace: workspaceid.CustomerZero}
}

func TestRunnerRows(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.December, 12, 5, 56, 7, 0, time.FixedZone("UTC+5", 5*60*60))
	before := at.Add(-60 * time.Second)
	for _, tc := range []struct {
		name     string
		prev     *RunnerSample
		cpuUsec  int64
		interval float64
		cpuPct   *float64
	}{
		{name: "50 percent", prev: &RunnerSample{Reading: RunnerReading{CPUUsec: 1000000}, At: before}, cpuUsec: 31000000, interval: 60, cpuPct: seatFloatPtr(50)},
		{name: "no previous reading", cpuUsec: 31000000, interval: 60},
		{name: "zero elapsed time", prev: &RunnerSample{Reading: RunnerReading{CPUUsec: 1000000}, At: at}, cpuUsec: 31000000, interval: 60},
		{name: "counter went back", prev: &RunnerSample{Reading: RunnerReading{CPUUsec: 31000000}, At: at.Add(-30 * time.Second)}, cpuUsec: 1000000, interval: 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cur := RunnerSample{Reading: RunnerReading{CurrentBytes: 536870912, PeakBytes: 2147483648, CPUUsec: tc.cpuUsec}, At: at}
			want := []Row{runnerRowWant("dep-ctr", tc.interval, tc.cpuPct, 536870912),
				runnerRowWant("dep-ctr-peak", tc.interval, nil, 2147483648)}
			if got := RunnerRows("dep", "ctr", cur, tc.prev); !reflect.DeepEqual(got, want) {
				t.Fatalf("RunnerRows(%s) = %+v; want %+v", tc.name, got, want)
			}
		})
	}
	t.Run("limit copies", func(t *testing.T) {
		t.Parallel()
		cur := RunnerSample{Reading: RunnerReading{LimitBytes: seatInt64Ptr(1073741824)}, At: at}
		rows := RunnerRows("dep", "ctr", cur, nil)
		if rows[0].MemLimitBytes == nil || rows[1].MemLimitBytes == nil ||
			rows[0].MemLimitBytes == cur.Reading.LimitBytes || rows[1].MemLimitBytes == cur.Reading.LimitBytes ||
			rows[0].MemLimitBytes == rows[1].MemLimitBytes {
			t.Fatalf("each row needs its own copy of the limit: %p, %p", rows[0].MemLimitBytes, rows[1].MemLimitBytes)
		}
		if rows := RunnerRows("dep", "ctr", RunnerSample{At: at}, nil); rows[0].MemLimitBytes != nil || rows[1].MemLimitBytes != nil {
			t.Fatalf("no limit gave %p, %p; want nil", rows[0].MemLimitBytes, rows[1].MemLimitBytes)
		}
	})
}
