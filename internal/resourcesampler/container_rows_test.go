package resourcesampler

import (
	"reflect"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/workspaceid"
)

const (
	containerMem = int64(536870912)
	nsPerSec     = int64(1000000000)
)

func containerReadingAt(container string, usageNs int64, cpuAt time.Time) ContainerReading {
	return ContainerReading{Pod: "runner-1", Namespace: "gastown", Container: container,
		CPUUsageCoreNanoSeconds: seatInt64Ptr(usageNs), CPUTime: &cpuAt, MemoryWorkingSetBytes: seatInt64Ptr(containerMem)}
}

func containerRowWant(container, ts string, interval float64, cpuPct *float64) Row {
	return Row{V: SchemaVersion, TS: ts, IntervalS: interval, Source: "k8s", Class: "pod", Component: "gastown",
		Name: "runner-1/" + container, CPUPct: cpuPct, MemBytes: containerMem, Workspace: workspaceid.CustomerZero}
}

func TestContainerRows(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, time.December, 24, 13, 30, 0, 0, time.UTC)
	t1 := t0.Add(60 * time.Second)
	const ts0, ts1 = "2026-12-24T13:30:00Z", "2026-12-24T13:31:00Z"
	first := []ContainerReading{containerReadingAt("runner", 1*nsPerSec, t0), containerReadingAt("dind", 0, t0)}
	for _, tc := range []struct {
		name      string
		prev, cur []ContainerReading
		at        time.Time
		want      []Row
	}{
		{name: "first reading has no cpu_pct", cur: first, at: t0,
			want: []Row{containerRowWant("runner", ts0, 30, nil), containerRowWant("dind", ts0, 30, nil)}},
		{name: "second reading gives cpu_pct per container", prev: first, cur: []ContainerReading{containerReadingAt("runner", 31*nsPerSec, t1), containerReadingAt("dind", 15*nsPerSec, t1)}, at: t1,
			want: []Row{containerRowWant("runner", ts1, 60, seatFloatPtr(50)), containerRowWant("dind", ts1, 60, seatFloatPtr(25))}},
		{name: "a total that went down gives null", prev: []ContainerReading{containerReadingAt("runner", 31*nsPerSec, t0)},
			cur: []ContainerReading{containerReadingAt("runner", 1*nsPerSec, t1)}, at: t1,
			want: []Row{containerRowWant("runner", ts1, 60, nil)}},
		{name: "a vanished container is not kept", prev: first, cur: []ContainerReading{containerReadingAt("runner", 31*nsPerSec, t1)}, at: t1,
			want: []Row{containerRowWant("runner", ts1, 60, seatFloatPtr(50))}},
		{name: "a zero span gives null", prev: []ContainerReading{containerReadingAt("runner", 1*nsPerSec, t1)},
			cur: []ContainerReading{containerReadingAt("runner", 31*nsPerSec, t1)}, at: t1,
			want: []Row{containerRowWant("runner", ts1, 30, nil)}},
		{name: "a missing usage gives null", prev: []ContainerReading{containerReadingAt("runner", 1*nsPerSec, t0)},
			cur: []ContainerReading{{Pod: "runner-1", Namespace: "gastown", Container: "runner", CPUTime: &t1, MemoryWorkingSetBytes: seatInt64Ptr(containerMem)}}, at: t1,
			want: []Row{containerRowWant("runner", ts1, 60, nil)}},
		{name: "a container with no working set gets no row", cur: []ContainerReading{
			{Pod: "runner-1", Namespace: "gastown", Container: "runner", CPUUsageCoreNanoSeconds: seatInt64Ptr(1 * nsPerSec), CPUTime: &t0},
			containerReadingAt("dind", 0, t0)}, at: t0,
			want: []Row{containerRowWant("dind", ts0, 30, nil)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rows, keep := ContainerRows(tc.cur, tc.prev, tc.at)
			if !reflect.DeepEqual(rows, tc.want) || !reflect.DeepEqual(keep, tc.cur) {
				t.Fatalf("ContainerRows(%s) = %+v, keep %d readings; want %+v, keep %d readings", tc.name, rows, len(keep), tc.want, len(tc.cur))
			}
		})
	}
}
