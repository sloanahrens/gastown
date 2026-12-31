package metrics

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/land"
)

// gateRunHeader is the column list gate_runs.csv is written under, in order.
var gateRunHeader = []string{"ts", "rig", "bead", "sha", "run_id", "queue_s", "run_s", "setup_s", "lint_s", "build_s", "unit_wall_s", "tier_s", "tier_bar_s", "over", "pole_pkg", "pole_s", "num_cpu", "gomaxprocs", "cgroup", "cached_pkgs", "passed", "running_runs", "runner_periods", "runner_throttled", "runner_throttled_usec", "runner_usage_usec", "load1", "runner_cpu_some_usec", "runner_cpu_full_usec", "runner_memory_some_usec", "runner_memory_full_usec"}

// gateRunFixture is a run with every field off its zero value.
func gateRunFixture() land.GateRun {
	return land.GateRun{
		TS: time.Date(2026, 11, 19, 4, 19, 5, 0, time.UTC), Rig: "gastown", Bead: "gt-qh6p8w", SHA: "4436f7b1", RunID: "run-1",
		QueueS: 12.5, RunS: 139, SetupS: 2, LintS: 3.25, BuildS: 20, UnitWallS: 110, TierS: 60, TierBarS: 45,
		Over: true, PolePkg: "internal/land", PoleS: 40,
		NumCPU: 24, GOMAXPROCS: 8, Cgroup: "/gt/polecats/dementus", CachedPkgs: 3, Passed: true,
		RunningRuns: 2, RunnerPeriods: 100, RunnerThrottled: 7, RunnerThrottledUsec: 900,
	}
}

// gateRunByName maps one row's cells to their header names.
func gateRunByName(t *testing.T, columns, row []string) map[string]string {
	t.Helper()
	if len(row) != len(columns) {
		t.Fatalf("row has %d cells, header has %d", len(row), len(columns))
	}
	cells := make(map[string]string, len(columns))
	for i, name := range columns {
		cells[name] = row[i]
	}
	return cells
}

// loadOf is a pointer to a host load1 reading, for a run that has one.
func loadOf(v float64) *float64 {
	return &v
}

func TestGateRunRowsHeaderAndOneRowPerRunWithBooleansAsOneOrZero(t *testing.T) {
	t.Parallel()
	failed := gateRunFixture()
	failed.Bead = "gt-other"
	failed.Over = false
	failed.Passed = false
	columns, rows := GateRunRows([]land.GateRun{gateRunFixture(), failed})
	if !slices.Equal(columns, gateRunHeader) {
		t.Errorf("header = %v, want %v", columns, gateRunHeader)
	}
	if len(rows) != 2 {
		t.Fatalf("two runs gave %d rows, want 2", len(rows))
	}
	passed := gateRunByName(t, columns, rows[0])
	if passed["over"] != "1" || passed["passed"] != "1" {
		t.Errorf("passing run over/passed = %q/%q, want 1/1", passed["over"], passed["passed"])
	}
	failedCells := gateRunByName(t, columns, rows[1])
	if failedCells["over"] != "0" || failedCells["passed"] != "0" || failedCells["bead"] != "gt-other" {
		t.Errorf("failing run over/passed/bead = %q/%q/%q, want 0/0/gt-other", failedCells["over"], failedCells["passed"], failedCells["bead"])
	}
}

func TestGateRunRowsCellFormats(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		edit   func(*land.GateRun)
		column string
		want   string
	}{
		{"a time is written in UTC", func(r *land.GateRun) { r.TS = time.Date(2026, 11, 19, 6, 19, 5, 0, time.FixedZone("UTC+2", 7200)) }, "ts", "2026-11-19T04:19:05Z"},
		{"an unset time is an empty cell", func(r *land.GateRun) { r.TS = time.Time{} }, "ts", ""},
		{"empty text is an empty cell", func(r *land.GateRun) { r.PolePkg = "" }, "pole_pkg", ""},
		{"a fractional seconds value keeps its digits", func(*land.GateRun) {}, "lint_s", "3.25"},
		{"a whole seconds value keeps its .0", func(*land.GateRun) {}, "setup_s", "2.0"},
		{"a zero stage time is 0.0", func(r *land.GateRun) { r.SetupS = 0 }, "setup_s", "0.0"},
		{"a zero counter is 0", func(r *land.GateRun) { r.RunnerThrottled = 0 }, "runner_throttled", "0"},
		{"a runner's CPU time used is its usage in microseconds", func(r *land.GateRun) { r.RunnerUsageUsec = 4200000; r.Load1 = loadOf(35.93) }, "runner_usage_usec", "4200000"},
		{"a host load1 reading keeps its digits", func(r *land.GateRun) { r.RunnerUsageUsec = 4200000; r.Load1 = loadOf(35.93) }, "load1", "35.93"},
		{"a run with no load reading is an empty load1 cell", func(r *land.GateRun) { r.Load1 = nil }, "load1", ""},
		{"a run written before usage existed reads 0", func(r *land.GateRun) { r.RunnerUsageUsec = 0 }, "runner_usage_usec", "0"},
		{"a run whose usage reading was not taken is -1", func(r *land.GateRun) { r.RunnerUsageUsec = -1 }, "runner_usage_usec", "-1"},
		{"a runner's some CPU stall total is -1 when not taken", func(r *land.GateRun) { r.RunnerCPUSomeUsec = -1 }, "runner_cpu_some_usec", "-1"},
		{"a runner's full CPU stall total is -1 when not taken", func(r *land.GateRun) { r.RunnerCPUFullUsec = -1 }, "runner_cpu_full_usec", "-1"},
		{"a runner's some memory stall total is -1 when not taken", func(r *land.GateRun) { r.RunnerMemorySomeUsec = -1 }, "runner_memory_some_usec", "-1"},
		{"a runner's full memory stall total is -1 when not taken", func(r *land.GateRun) { r.RunnerMemoryFullUsec = -1 }, "runner_memory_full_usec", "-1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := gateRunFixture()
			tc.edit(&run)
			columns, rows := GateRunRows([]land.GateRun{run})
			if got := gateRunByName(t, columns, rows[0])[tc.column]; got != tc.want {
				t.Errorf("%s = %q, want %q", tc.column, got, tc.want)
			}
		})
	}
}

// TestGateRunRowsLegacyJSONWithoutStallTotalsRendersZero decodes a row written before the
// stall total fields existed; all four cells read 0, never empty.
func TestGateRunRowsLegacyJSONWithoutStallTotalsRendersZero(t *testing.T) {
	t.Parallel()
	var run land.GateRun
	if err := json.Unmarshal([]byte(`{"ts":"2026-11-19T04:19:05Z","rig":"gastown","bead":"gt-qh6p8w"}`), &run); err != nil {
		t.Fatalf("decode legacy gate run: %v", err)
	}
	columns, rows := GateRunRows([]land.GateRun{run})
	cells := gateRunByName(t, columns, rows[0])
	for _, name := range []string{"runner_cpu_some_usec", "runner_cpu_full_usec", "runner_memory_some_usec", "runner_memory_full_usec"} {
		if cells[name] != "0" {
			t.Errorf("%s = %q, want 0", name, cells[name])
		}
	}
}
