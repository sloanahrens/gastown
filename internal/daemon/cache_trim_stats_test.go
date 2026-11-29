package daemon

import (
	"maps"
	"strings"
	"testing"
)

const goodTrimPlanLine = "plan files=3 total_bytes=140 planned_bytes=80 protected_bytes=6 young_bytes=5 over_bytes=7 headers=2 walk_ms=11 header_ms=7\n"

const goodTrimRemovalLine = "removal removed_bytes=40 elapsed_ms=25\n"

var goodTrimPlanStats = map[string]int64{"claim_files": 3, "claim_bytes_before": 140, "planned_bytes": 80, "protected_bytes": 6, "young_bytes": 5, "over_bytes": 7, "headers_read": 2, "walk_ms": 11, "header_ms": 7}

func TestCacheTrimStatsParse(t *testing.T) {
	t.Parallel()
	plan := func(old, new string) string { return strings.Replace(goodTrimPlanLine, old, new, 1) }
	long := strings.Replace(goodTrimPlanLine, "files=3", "files="+strings.Repeat("0", 160)+"3", 1)
	long = strings.Replace(long, " header_ms=7", "", 1)
	unknownRun := strings.Repeat("x", 250) + "=1"
	nonNumericRun := strings.Repeat("z", 250)
	cases := []struct {
		name     string
		log      string
		call     func(string) (map[string]int64, error)
		want     map[string]int64
		err      string
		notHolds string
	}{
		{"plan among other lines", "listing\n" + goodTrimPlanLine + "wrote 3 paths\n", cacheTrimPlanStats, goodTrimPlanStats, "", ""},
		{"removal among other lines", "trimming\n" + goodTrimRemovalLine + "removed 3 absent 1 kept 2\n", cacheTrimRemovalStats, map[string]int64{"removed_bytes": 40, "removal_ms": 25}, "", ""},
		{"no plan line", "listing\nremoved 3 absent 1 kept 2\n", cacheTrimPlanStats, nil, "holds 0 plan lines", ""},
		{"missing field", plan("over_bytes=7 ", ""), cacheTrimPlanStats, nil, `is missing the field "over_bytes"`, ""},
		{"repeated field", plan("header_ms=7", "header_ms=7 walk_ms=9"), cacheTrimPlanStats, nil, `repeats the field "walk_ms"`, ""},
		{"unknown field", plan("over_bytes=7", "over_bytes=7 mystery=1"), cacheTrimPlanStats, nil, `unknown or malformed field`, ""},
		{"field without a value", plan("headers=2", "headers"), cacheTrimPlanStats, nil, `unknown or malformed field`, ""},
		{"negative field", plan("over_bytes=7", "over_bytes=-7"), cacheTrimPlanStats, nil, `has field "over_bytes" that is not a non-negative int64`, ""},
		{"plus-signed field", plan("over_bytes=7", "over_bytes=+7"), cacheTrimPlanStats, nil, `has field "over_bytes" that is not a non-negative int64`, ""},
		{"non-numeric field", plan("young_bytes=5", "young_bytes=five"), cacheTrimPlanStats, nil, `has field "young_bytes" that is not a non-negative int64`, ""},
		{"two plan lines", goodTrimPlanLine + goodTrimPlanLine, cacheTrimPlanStats, nil, "holds 2 plan lines", ""},
		{"cut final plan line", strings.TrimSuffix(goodTrimPlanLine, "\n"), cacheTrimPlanStats, nil, "no final newline: a cut log", ""},
		{"removal missing a field", "removal removed_bytes=40\n", cacheTrimRemovalStats, nil, `is missing the field "elapsed_ms"`, ""},
		{"long line quotes its first 80 runes", long, cacheTrimPlanStats, nil, `"` + long[:80] + `"`, ""},
		{"unknown field past 80 bytes does not reach the error", strings.TrimSuffix(goodTrimPlanLine, "\n") + " " + unknownRun + "\n", cacheTrimPlanStats, nil, "unknown or malformed field", unknownRun},
		{"non-numeric value past 80 bytes does not reach the error", plan("over_bytes=7", "over_bytes="+nonNumericRun), cacheTrimPlanStats, nil, `has field "over_bytes" that is not a non-negative int64`, nonNumericRun},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, err := c.call(c.log)
			if c.err != "" {
				if err == nil || got != nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("%s: got %v, %v; want a nil map and an error saying %q", c.name, got, err, c.err)
				}
				if c.notHolds != "" && strings.Contains(err.Error(), c.notHolds) {
					t.Fatalf("%s: error holds the log run %q: %v", c.name, c.notHolds, err)
				}
				return
			}
			if err != nil || !maps.Equal(got, c.want) {
				t.Fatalf("%s: got %v, %v; want %v", c.name, got, c.want, err)
			}
		})
	}
}
