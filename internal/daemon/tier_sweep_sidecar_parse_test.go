package daemon

import "testing"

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
