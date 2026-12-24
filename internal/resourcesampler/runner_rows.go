package resourcesampler

import (
	"time"

	"github.com/steveyegge/gastown/internal/workspaceid"
)

// RunnerSample is one runner container's cgroup reading and the time it was read.
type RunnerSample struct {
	Reading RunnerReading
	At      time.Time
}

// RunnerRows builds the current-, peak- and anon-memory rows of one runner container
// reading; the current row carries cpu_pct from prev when it can be measured.
func RunnerRows(deployment, container string, cur RunnerSample, prev *RunnerSample) []Row {
	ts, interval, cpuPct := cur.At.UTC().Format(tsLayout), 60.0, (*float64)(nil)
	if prev != nil {
		if span := cur.At.Sub(prev.At); span > 0 {
			interval = span.Seconds()
			if cur.Reading.CPUUsec >= prev.Reading.CPUUsec {
				pct := float64(cur.Reading.CPUUsec-prev.Reading.CPUUsec) / (span.Seconds() * 1e6) * 100
				cpuPct = &pct
			}
		}
	}
	component := deployment + "-" + container
	return []Row{
		runnerRow(ts, component, deployment, interval, cpuPct, cur.Reading.CurrentBytes, cur.Reading.LimitBytes),
		runnerRow(ts, component+"-peak", deployment, interval, nil, cur.Reading.PeakBytes, cur.Reading.LimitBytes),
		runnerRow(ts, component+"-anon", deployment, interval, nil, cur.Reading.AnonBytes, cur.Reading.LimitBytes),
	}
}

func runnerRow(ts, component, deployment string, interval float64, cpuPct *float64, mem int64, limit *int64) Row {
	row := Row{V: SchemaVersion, TS: ts, IntervalS: interval, Source: "k8s", Class: "ci",
		Component: component, Name: deployment, CPUPct: cpuPct, MemBytes: mem, Workspace: workspaceid.CustomerZero}
	if limit != nil {
		copied := *limit
		row.MemLimitBytes = &copied
	}
	return row
}
