package daemon

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// RunnerPressure holds the runner container's cumulative cgroup v2 cpu and memory stall totals, in microseconds; UnknownLines counts the grep lines of any other kind that ParsePressure ignored.
type RunnerPressure struct {
	CPUSome, CPUFull, MemorySome, MemoryFull int64
	UnknownLines                             int
}

// runnerPressureFiles are the cgroup v2 PSI files the pressure read greps, CPU first so the parser keys built from them line up with RunnerPressure's fields.
var runnerPressureFiles = []string{"/sys/fs/cgroup/cpu.pressure", "/sys/fs/cgroup/memory.pressure"}

// runnerPressureKeys are the four grep output keys ParsePressure requires, built from runnerPressureFiles: some then full for each file.
var runnerPressureKeys = func() []string {
	keys := make([]string, 0, 2*len(runnerPressureFiles))
	for _, file := range runnerPressureFiles {
		keys = append(keys, file+":some", file+":full")
	}
	return keys
}()

// ParsePressure parses the four PSI stall totals from the text of one grep of both
// pressure files; it reads no file. A missing or repeated known line, or a known
// line whose total is not a count, is an error; a line of any other kind is
// ignored, its total unparsed, and counted in UnknownLines.
func ParsePressure(text string) (RunnerPressure, error) {
	known := make(map[string]struct{}, len(runnerPressureKeys))
	for _, k := range runnerPressureKeys {
		known[k] = struct{}{}
	}
	got := map[string]int64{}
	unknown := 0
	for _, line := range strings.Split(text, "\n") {
		parts := strings.Fields(line)
		if len(parts) == 0 {
			continue
		}
		if _, ok := known[parts[0]]; !ok {
			unknown++
			continue
		}
		if _, dup := got[parts[0]]; dup {
			return RunnerPressure{}, fmt.Errorf("pressure output names %s twice", parts[0])
		}
		total := ""
		if v, ok := strings.CutPrefix(parts[len(parts)-1], "total="); ok {
			total = v
		}
		n, err := strconv.ParseUint(total, 10, 63)
		if err != nil {
			return RunnerPressure{}, fmt.Errorf("pressure total for %s is not a count: %q", parts[0], total)
		}
		got[parts[0]] = int64(n)
	}
	for _, k := range runnerPressureKeys {
		if _, ok := got[k]; !ok {
			return RunnerPressure{}, fmt.Errorf("pressure output carries no %s line", k)
		}
	}
	return RunnerPressure{CPUSome: got[runnerPressureKeys[0]], CPUFull: got[runnerPressureKeys[1]], MemorySome: got[runnerPressureKeys[2]], MemoryFull: got[runnerPressureKeys[3]], UnknownLines: unknown}, nil
}

// runnerPressureArgs builds the grep argv for the named runner pod from runnerPressureFiles.
func runnerPressureArgs(pod string) []string {
	args := []string{"-n", "forgejo", "exec", pod, "-c", "dind", "--", "grep", "."}
	return append(args, runnerPressureFiles...)
}

// ReadRunnerPressure returns the four pressure stall totals of the pod podLabel selects through exec: the pod lookup first, then one grep of both pressure files in that pod's dind container. A failed lookup, read or parse is an error, never a zero.
func ReadRunnerPressure(ctx context.Context, exec func(context.Context, ...string) (string, error), podLabel string) (RunnerPressure, error) {
	pod, err := runnerPodName(ctx, exec, podLabel)
	if err == nil {
		var text string
		if text, err = exec(ctx, runnerPressureArgs(pod)...); err == nil {
			return ParsePressure(text)
		}
	}
	return RunnerPressure{}, fmt.Errorf("reading the runner's pressure: %w", err)
}
