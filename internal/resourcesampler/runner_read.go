package resourcesampler

import (
	"fmt"
	"strings"
)

// RunnerCgroupFiles are the cgroup files one runner container read prints, in order.
var RunnerCgroupFiles = []string{"memory.current", "memory.peak", "memory.max", "cpu.stat"}

// RunnerReading is one read of a runner container's cgroup memory and CPU files; LimitBytes is nil for no limit.
type RunnerReading struct {
	CurrentBytes, PeakBytes int64
	LimitBytes              *int64
	CPUUsec                 int64
}

// ParseRunnerCgroup parses one read of a runner container's cgroup files: each file in RunnerCgroupFiles
// under its "@@ <file> @@" marker, then "@@ end @@". CRLF is accepted; a bad read is an error and the zero reading.
func ParseRunnerCgroup(text string) (reading RunnerReading, err error) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var bodies []string
	at := 0
	for _, name := range RunnerCgroupFiles {
		if at >= len(lines) || lines[at] != "@@ "+name+" @@" {
			return RunnerReading{}, fmt.Errorf("the read prints no %s", name)
		}
		start := at + 1
		for at = start; at < len(lines) && !seatCgroupMarker.MatchString(lines[at]); at++ {
		}
		bodies = append(bodies, strings.Join(lines[start:at], "\n"))
	}
	if at >= len(lines) || lines[at] != "@@ end @@" {
		return RunnerReading{}, fmt.Errorf("the read ends before its end marker")
	}
	if reading.CurrentBytes, err = parseCgroupBytes("memory.current", bodies[0]); err != nil {
		return RunnerReading{}, err
	}
	if reading.PeakBytes, err = parseCgroupBytes("memory.peak", bodies[1]); err != nil {
		return RunnerReading{}, err
	}
	if reading.LimitBytes, err = parseMemoryMax(bodies[2]); err != nil {
		return RunnerReading{}, err
	}
	if reading.CPUUsec, err = parseUsageUsec(bodies[3]); err != nil {
		return RunnerReading{}, err
	}
	return reading, nil
}
