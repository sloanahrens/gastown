package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// RunnerThrottle is one cumulative reading of the runner container's cgroup v2 cpu.stat.
type RunnerThrottle struct {
	Periods       int64
	Throttled     int64
	ThrottledUsec int64
	// UsageUsec is the container's cumulative CPU time used, -1 when cpu.stat has no usage_usec line.
	UsageUsec int64
}

// runnerThrottleKeys are the counters a reading needs, in missing-key order.
var runnerThrottleKeys = []string{"nr_periods", "nr_throttled", "throttled_usec"}

// runnerUsageKey is the cumulative CPU time counter. A cpu.stat without it still parses, with -1.
const runnerUsageKey = "usage_usec"

// runnerThrottleArgs reads the named runner pod's dind cpu.stat through kubectl.
// The pod is named outright: execing into deploy/forgejo-runner gets the
// Deployment, which the sweep-runner Role does not grant (gt-3g3nm4).
func runnerThrottleArgs(pod string) []string {
	return []string{"-n", "forgejo", "exec", pod, "-c", "dind", "--", "cat", "/sys/fs/cgroup/cpu.stat"}
}

// ParseCPUStat reads cgroup v2 cpu.stat's three throttle counters and its optional
// usage_usec. A missing counter or a line that is not one count errors naming the key,
// never zero; a missing usage_usec reads as -1.
func ParseCPUStat(text string) (RunnerThrottle, error) {
	counts := make(map[string]int64, len(runnerThrottleKeys)+1)
	for _, line := range strings.Split(text, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || !(key == runnerUsageKey || slices.Contains(runnerThrottleKeys, key)) {
			continue
		}
		if _, dup := counts[key]; dup {
			return RunnerThrottle{}, fmt.Errorf("cpu.stat names %s twice", key)
		}
		n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil || n < 0 {
			return RunnerThrottle{}, fmt.Errorf("cpu.stat's %s is not a count", key)
		}
		counts[key] = n
	}
	for _, key := range runnerThrottleKeys {
		if _, ok := counts[key]; !ok {
			return RunnerThrottle{}, fmt.Errorf("cpu.stat carries no %s", key)
		}
	}
	usage, ok := counts[runnerUsageKey]
	if !ok {
		usage = -1
	}
	return RunnerThrottle{Periods: counts["nr_periods"], Throttled: counts["nr_throttled"], ThrottledUsec: counts["throttled_usec"], UsageUsec: usage}, nil
}

// ReadRunnerThrottle reads the runner pod's cpu.stat through exec, the caller's
// seam: the pod lookup first, then the read inside the pod it names. A missing
// seam, a failed lookup or a failed read is an error, never a zero.
func ReadRunnerThrottle(ctx context.Context, exec func(ctx context.Context, args ...string) (string, error)) (RunnerThrottle, error) {
	if exec == nil {
		return RunnerThrottle{}, errors.New("no exec seam, so the runner's cpu.stat cannot be read")
	}
	pod, err := runnerPodName(ctx, exec)
	if err != nil {
		return RunnerThrottle{}, fmt.Errorf("reading the runner's cpu.stat: %w", err)
	}
	text, err := exec(ctx, runnerThrottleArgs(pod)...)
	if err == nil {
		var t RunnerThrottle
		if t, err = ParseCPUStat(text); err == nil {
			return t, nil
		}
	}
	return RunnerThrottle{}, fmt.Errorf("reading the runner's cpu.stat: %w", err)
}

// runnerPodArgs lists the forgejo-runner pods by the label the CI cache trim selects them with.
var runnerPodArgs = []string{"get", "pods", "-n", ciCacheNamespace, "-l", ciCachePodLabel, "-o", "name"}

// runnerPodName returns the one forgejo-runner pod the label lookup names through
// exec, the caller's seam. Zero or several pods is an error naming the count, and
// a failed lookup is wrapped, never read as a runner that does not exist.
func runnerPodName(ctx context.Context, exec func(ctx context.Context, args ...string) (string, error)) (string, error) {
	if exec == nil {
		return "", errors.New("no exec seam, so the runner pod cannot be found")
	}
	out, err := exec(ctx, slices.Clone(runnerPodArgs)...)
	if err != nil {
		return "", fmt.Errorf("finding the runner pod: %w", err)
	}
	var pods []string
	for _, line := range strings.Split(out, "\n") {
		if name := strings.TrimPrefix(strings.TrimSpace(line), "pod/"); name != "" {
			pods = append(pods, name)
		}
	}
	if len(pods) != 1 {
		return "", fmt.Errorf("found %d runner pods, want exactly one", len(pods))
	}
	return pods[0], nil
}
