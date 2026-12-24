package resourcesampler

import (
	"time"

	"github.com/steveyegge/gastown/internal/workspaceid"
)

// ContainerRows builds one k8s row per container reading in cur, in summary order, and returns
// the readings to keep as the next tick's baseline. cpu_pct is the percent of one core the
// container used since its reading in prev; it is null with no previous reading, a missing cpu
// usage or cpu time, a zero span, or a usage total that went down. A container with no
// working-set reading gets no row, since mem_bytes cannot be null. A container absent from cur
// is not kept, so it has no baseline if it returns.
func ContainerRows(cur, prev []ContainerReading, at time.Time) ([]Row, []ContainerReading) {
	before := make(map[string]ContainerReading, len(prev))
	for _, p := range prev {
		before[p.Namespace+"/"+p.Pod+"/"+p.Container] = p
	}
	ts := at.UTC().Format(tsLayout)
	var rows []Row
	for _, c := range cur {
		if c.MemoryWorkingSetBytes == nil {
			continue
		}
		interval, cpuPct := DefaultInterval.Seconds(), (*float64)(nil)
		if p, ok := before[c.Namespace+"/"+c.Pod+"/"+c.Container]; ok && c.CPUTime != nil && p.CPUTime != nil {
			if span := c.CPUTime.Sub(*p.CPUTime); span > 0 {
				interval = span.Seconds()
				if c.CPUUsageCoreNanoSeconds != nil && p.CPUUsageCoreNanoSeconds != nil && *c.CPUUsageCoreNanoSeconds >= *p.CPUUsageCoreNanoSeconds {
					pct := float64(*c.CPUUsageCoreNanoSeconds-*p.CPUUsageCoreNanoSeconds) / (span.Seconds() * 1e9) * 100
					cpuPct = &pct
				}
			}
		}
		rows = append(rows, Row{V: SchemaVersion, TS: ts, IntervalS: interval, Source: "k8s", Class: "pod",
			Component: c.Namespace, Name: c.Pod + "/" + c.Container, CPUPct: cpuPct,
			MemBytes: *c.MemoryWorkingSetBytes, Workspace: workspaceid.CustomerZero})
	}
	return rows, cur
}
