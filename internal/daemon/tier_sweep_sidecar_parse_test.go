package daemon

import (
	"strconv"
	"testing"
)

func TestParseDindCgroup(t *testing.T) {
	t.Parallel()
	out := "usage_usec 1\nnr_throttled 3\nthrottled_usec 2\n"
	got, err := parseDindCgroup([]byte(out + "4096"))
	if err != nil || got.UsageUS != 1 || got.ThrottledUS != 2 || got.NrThrottled != 3 || got.MemoryPeak == nil || *got.MemoryPeak != 4096 {
		t.Fatalf("with a peak: %+v, %v", got, err)
	}
	if got, err := parseDindCgroup([]byte(out)); err != nil || got.UsageUS != 1 || got.ThrottledUS != 2 || got.NrThrottled != 3 || got.MemoryPeak != nil {
		t.Fatalf("without a peak: %+v, %v", got, err)
	}
}

func TestParseDindCgroupRefusals(t *testing.T) {
	t.Parallel()
	for out, want := range map[string]string{
		"usage_usec 1\nnr_throttled 2\n":                      "no throttled_usec line",
		"usage_usec x\nnr_throttled 2\nthrottled_usec 3\n":    "usage_usec is not an integer",
		"usage_usec 1\nnr_throttled 2\nthrottled_usec 3\nx\n": "memory.peak is not an integer",
	} {
		if _, err := parseDindCgroup([]byte(out)); err == nil || err.Error() != want {
			t.Errorf("parseDindCgroup(%q) = %v, want %q", out, err, want)
		}
	}
}

func TestDindCgroupMemoryParse(t *testing.T) {
	t.Parallel()
	const base = "usage_usec 1\nnr_throttled 2\nthrottled_usec 3\n"
	for out, want := range map[string][3]string{
		base + "memory_current 5\nmax 6\noom_kill 7\n": {"5", "6", "7"},
		base:                        {"nil", "nil", "nil"},
		base + "memory_current 5\n": {"5", "nil", "nil"},
		base + "max 6\n":            {"nil", "6", "nil"},
		base + "oom_kill 7\n":       {"nil", "nil", "7"},
		base + "low 1\nhigh 2\noom 3\noom_group_kill 4\n": {"nil", "nil", "nil"},
	} {
		got, err := parseDindCgroup([]byte(out))
		if err != nil {
			t.Fatalf("parseDindCgroup(%q): %v", out, err)
		}
		if have := [3]string{intStr(got.MemoryCurrent), intStr(got.MemoryMaxEvents), intStr(got.OOMKill)}; have != want {
			t.Errorf("parseDindCgroup(%q) = %v, want %v", out, have, want)
		}
	}
}

func TestDindCgroupMemoryRefusals(t *testing.T) {
	t.Parallel()
	const base = "usage_usec 1\nnr_throttled 2\nthrottled_usec 3\n"
	for out, want := range map[string]string{
		base + "memory_current x\n": "memory_current is not an integer",
		base + "max x\n":            "max is not an integer",
		base + "oom_kill x\n":       "oom_kill is not an integer",
	} {
		if _, err := parseDindCgroup([]byte(out)); err == nil || err.Error() != want {
			t.Errorf("parseDindCgroup(%q) = %v, want %q", out, err, want)
		}
	}
}

func intStr(p *int64) string {
	if p == nil {
		return "nil"
	}
	return strconv.FormatInt(*p, 10)
}
