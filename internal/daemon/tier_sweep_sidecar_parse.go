package daemon

import (
	"fmt"
	"strconv"
	"strings"
)

type dindCgroup struct {
	UsageUS, ThrottledUS, NrThrottled       int64
	MemoryPeak                              *int64
	MemoryCurrent, MemoryMaxEvents, OOMKill *int64
}

// parseDindCgroup reads the cpu.stat lines the dind step prints, then the bare
// number memory.peak prints, then the memory_current and memory.events lines
// (max, oom_kill). A missing counter or non-integer value errors naming that line.
func parseDindCgroup(out []byte) (dindCgroup, error) {
	counts := map[string]int64{}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		key := "memory.peak"
		if len(f) == 2 {
			key = f[0]
		} else if len(f) != 1 {
			continue
		}
		n, err := strconv.ParseInt(f[len(f)-1], 10, 64)
		if err != nil {
			return dindCgroup{}, fmt.Errorf("%s is not an integer", key)
		}
		counts[key] = n
	}
	c := dindCgroup{UsageUS: counts["usage_usec"], ThrottledUS: counts["throttled_usec"], NrThrottled: counts["nr_throttled"]}
	if n, ok := counts["memory.peak"]; ok {
		c.MemoryPeak = &n
	}
	if n, ok := counts["memory_current"]; ok {
		c.MemoryCurrent = &n
	}
	if n, ok := counts["max"]; ok {
		c.MemoryMaxEvents = &n
	}
	if n, ok := counts["oom_kill"]; ok {
		c.OOMKill = &n
	}
	for _, key := range []string{"usage_usec", "throttled_usec", "nr_throttled"} {
		if _, ok := counts[key]; !ok {
			return dindCgroup{}, fmt.Errorf("no %s line", key)
		}
	}
	return c, nil
}
