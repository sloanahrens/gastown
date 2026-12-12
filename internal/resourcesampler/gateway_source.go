package resourcesampler

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/workspaceid"
)

// GatewayCgroupFiles are the cgroup files one gateway read prints, in order.
var GatewayCgroupFiles = []string{"memory.current", "memory.peak", "memory.max"}

// GatewayReading is one read of the gateway container's cgroup memory files; LimitBytes is nil for no limit.
type GatewayReading struct {
	CurrentBytes int64
	PeakBytes    int64
	LimitBytes   *int64
}

// ParseGatewayCgroup parses the text one read of the gateway container's cgroup
// files prints: each file in GatewayCgroupFiles under its "@@ <file> @@" marker,
// then "@@ end @@". A missing marker, or a memory.current or memory.peak that is
// not one non-negative integer, is an error and the zero reading, never no memory.
func ParseGatewayCgroup(text string) (GatewayReading, error) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var bodies []string
	at := 0
	for _, name := range GatewayCgroupFiles {
		if at >= len(lines) || lines[at] != "@@ "+name+" @@" {
			return GatewayReading{}, fmt.Errorf("the read prints no %s", name)
		}
		start := at + 1
		for at = start; at < len(lines) && !seatCgroupMarker.MatchString(lines[at]); at++ {
		}
		bodies = append(bodies, strings.Join(lines[start:at], "\n"))
	}
	if at >= len(lines) || lines[at] != "@@ end @@" {
		return GatewayReading{}, errors.New("the read ends before its end marker")
	}
	var reading GatewayReading
	var err error
	if reading.CurrentBytes, err = parseCgroupBytes("memory.current", bodies[0]); err != nil {
		return GatewayReading{}, err
	}
	if reading.PeakBytes, err = parseCgroupBytes("memory.peak", bodies[1]); err != nil {
		return GatewayReading{}, err
	}
	if reading.LimitBytes, err = parseMemoryMax(bodies[2]); err != nil {
		return GatewayReading{}, err
	}
	return reading, nil
}

// GatewayRows builds the "gateway" row (current memory) and the "gateway-peak"
// row (peak memory) of one reading, each with its own copy of the limit, nil
// when the reading has none.
func GatewayRows(r GatewayReading, now time.Time) []Row {
	ts := now.UTC().Format(tsLayout)
	return []Row{gatewayRow(ts, "gateway", r.CurrentBytes, r.LimitBytes), gatewayRow(ts, "gateway-peak", r.PeakBytes, r.LimitBytes)}
}

func gatewayRow(ts, component string, mem int64, limit *int64) Row {
	cluster := SandboxCluster
	row := Row{V: SchemaVersion, TS: ts, IntervalS: 60, Source: seatSource, Class: seatClass,
		Component: component, Name: "openshell-0", Cluster: &cluster, Workspace: workspaceid.CustomerZero, MemBytes: mem}
	if limit != nil {
		copied := *limit
		row.MemLimitBytes = &copied
	}
	return row
}
