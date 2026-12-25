package rehearsal

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRehearsalCIWalls(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	end := time.Date(2026, 11, 27, 11, 0, 0, 0, time.UTC)
	const head = "2026/11/27 10:39:20 landing_worker: [land] be-y6ig: stages: "
	tests := []struct {
		name, log string
		want      []float64
		bad       string
	}{
		{"a passed stage gives its wall", head + "ci 5m25s, om 16s (load1 53.7)\n", []float64{325}, ""},
		{"a failed stage still gives its wall", head + "ci 2m0s (exit 1), om 16s\n", []float64{120}, ""},
		{"a skipped stage gives no wall", head + "ci skipped (om rejected), om 16s\n", nil, ""},
		{"another bead whose id has a run id as prefix gives no wall", "2026/11/27 10:39:20 landing_worker: [land] be-y6ig.1: stages: ci 1m0s, om 16s\n", nil, ""},
		{"a line at the window start gives its wall", "2026/11/27 10:00:00 landing_worker: [land] be-y6ig: stages: ci 1m0s, om 16s\n", []float64{60}, ""},
		{"a line outside the window gives no wall", "2026/11/27 09:59:59 landing_worker: [land] be-y6ig: stages: ci 1m0s, om 16s\n" +
			"2026/11/27 11:00:00 landing_worker: [land] be-y6ig: stages: ci 2m0s, om 16s\n" +
			"2026/11/27 10:30:00 landing_worker: daemon started\n", nil, ""},
		{"an uncovered window is an error", "2026/11/27 11:00:00 landing_worker: [land] be-y6ig: stages: ci 1m0s, om 16s\n", nil, "does not cover the window"},
		{"a line with no stamp or no ci part gives no wall", "landing_worker: [land] be-y6ig: stages: ci 1m0s, om 16s\n" + head + "lint 18s, gate 92s, om 16s\n", nil, ""},
		{"every attempt counts", head + "ci 1m0s, om 16s\n" + head + "ci 2m0s (exit 1), om 16s\n", []float64{60, 120}, ""},
		{"an unreadable ci wall is an error naming the line", head + "ci soon, om 16s\n", nil, head + "ci soon, om 16s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := CIWalls(strings.NewReader(tt.log), []string{"be-y6ig"}, start, end)
			if tt.bad != "" {
				if err == nil || !strings.Contains(err.Error(), tt.bad) || got != nil {
					t.Fatalf("CIWalls(%q) = %v, %v; want nil and an error naming %q", tt.log, got, err, tt.bad)
				}
				return
			}
			if err != nil || !slices.Equal(got, tt.want) {
				t.Fatalf("CIWalls(%q) = %v, %v; want %v with no error", tt.log, got, err, tt.want)
			}
		})
	}
	if got, err := CIWalls(&failingReader{data: head + "ci 1m0s\n", err: errBoom}, []string{"be-y6ig"}, start, end); !errors.Is(err, errBoom) || got != nil {
		t.Fatalf("CIWalls read error = %v, %v; want nil and %v", got, err, errBoom)
	}
}
