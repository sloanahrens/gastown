package daemon

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// RunnerPressure holds the runner container's cumulative cgroup v2 cpu and memory stall totals, in microseconds.
type RunnerPressure struct {
	CPUSome, CPUFull, MemorySome, MemoryFull int64
}

// ParsePressure reads the four PSI stall totals from one grep of both pressure files, refusing a missing, repeated or non-count line.
func ParsePressure(text string) (RunnerPressure, error) {
	keys := []string{"/sys/fs/cgroup/cpu.pressure:some", "/sys/fs/cgroup/cpu.pressure:full", "/sys/fs/cgroup/memory.pressure:some", "/sys/fs/cgroup/memory.pressure:full"}
	got := map[string]int64{}
	for _, line := range strings.Split(text, "\n") {
		parts := strings.Fields(line)
		if len(parts) == 0 {
			continue
		}
		if _, dup := got[parts[0]]; dup {
			return RunnerPressure{}, fmt.Errorf("pressure output names %s twice", parts[0])
		}
		total := ""
		if v, ok := strings.CutPrefix(parts[len(parts)-1], "total="); ok {
			total = v
		}
		n, err := strconv.ParseInt(total, 10, 64)
		if err != nil || n < 0 {
			return RunnerPressure{}, fmt.Errorf("pressure total for %s is not a count: %q", parts[0], total)
		}
		got[parts[0]] = n
	}
	for _, k := range keys {
		if _, ok := got[k]; !ok {
			return RunnerPressure{}, fmt.Errorf("pressure output carries no %s line", k)
		}
	}
	return RunnerPressure{CPUSome: got[keys[0]], CPUFull: got[keys[1]], MemorySome: got[keys[2]], MemoryFull: got[keys[3]]}, nil
}

// ReadRunnerPressure returns the runner pod's four pressure totals through exec, erroring on a missing seam, failed lookup or failed read.
func ReadRunnerPressure(ctx context.Context, exec func(context.Context, ...string) (string, error)) (RunnerPressure, error) {
	pod, err := runnerPodName(ctx, exec)
	if err == nil {
		var text string
		if text, err = exec(ctx, "-n", "forgejo", "exec", pod, "-c", "dind", "--", "grep", ".", "/sys/fs/cgroup/cpu.pressure", "/sys/fs/cgroup/memory.pressure"); err == nil {
			return ParsePressure(text)
		}
	}
	return RunnerPressure{}, fmt.Errorf("reading the runner's pressure: %w", err)
}
