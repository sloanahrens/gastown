package land

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/steveyegge/gastown/internal/testpolicy/vetsummary"
)

// runnerTaskLine is the first line of a gate job log, as Forgejo's runner writes it.
const runnerTaskLine = "Runner 14b9572a-0fbc-4368-ac6b-63af30a5f49c (version:v13.2.0) " +
	"received task 20031 of job gate, triggered by event: push"

// TestParseGateRunLog reads a passing gate's log. Setup runs from the runner's task line to the
// first lint line, 16s; the repeated lint line at 10:00:17 leaves lint_s at 1.5.
func TestParseGateRunLog(t *testing.T) {
	t.Parallel()
	log := "2026-11-19T10:00:00Z " + runnerTaskLine + "\r\n" +
		"2026-11-19T10:00:16Z lint: golangci-lint run --timeout=5m\r\n" +
		"2026-11-19T10:00:17Z lint: hygiene scan\r\n" +
		"2026-11-19T10:00:17.5Z gate: build (go build ./...)\r\n" +
		"2026-11-19T10:00:21.5Z gate: unit tier (every package)\r\n" +
		"2026-11-19T10:02:30Z gate: PASSED in 139s wall\r\n"

	want := GateRun{SetupS: 16, LintS: 1.5, BuildS: 4, UnitWallS: 139, Passed: true}
	if got := ParseGateRunLog(log); !reflect.DeepEqual(got, want) {
		t.Errorf("ParseGateRunLog() = %+v, want %+v", got, want)
	}
}

// TestParseGateRunLogLintBesideTheTier reads a log in the gate's new order, where lint runs
// beside the unit tier so its output follows the tier: setup ends at the build line, build ends
// at the unit-tier line, and lint's seconds come from the "gate: check lint" line rather than
// the line order.
func TestParseGateRunLogLintBesideTheTier(t *testing.T) {
	t.Parallel()
	log := "2026-11-19T10:00:00Z " + runnerTaskLine + "\r\n" +
		"2026-11-19T10:00:16Z gate: build (go build ./...)\r\n" +
		"2026-11-19T10:00:20Z gate: unit tier (every package)\r\n" +
		"2026-11-19T10:00:21Z lint: golangci-lint run --timeout=5m\r\n" +
		"2026-11-19T10:01:00Z gate: check lint 25s\r\n" +
		"2026-11-19T10:01:00Z gate: check machinecheck 12s\r\n" +
		"2026-11-19T10:02:30Z gate: PASSED in 150s wall\r\n"

	want := GateRun{SetupS: 16, LintS: 25, BuildS: 4, UnitWallS: 150, Passed: true,
		Checks: map[string]float64{"lint": 25, "machinecheck": 12}}
	if got := ParseGateRunLog(log); !reflect.DeepEqual(got, want) {
		t.Errorf("ParseGateRunLog() = %+v, want %+v", got, want)
	}
}

// TestParseGateRunLogSetupWithNoBuildLine reads a log with a lint line and no build line, as a
// lint failure on the old recipe leaves: setup still runs from the task line to the first lint
// line, and lint has no span of its own.
func TestParseGateRunLogSetupWithNoBuildLine(t *testing.T) {
	t.Parallel()
	log := "2026-11-19T10:00:00Z " + runnerTaskLine + "\r\n" +
		"2026-11-19T10:00:16Z lint: golangci-lint run --timeout=5m\r\n" +
		"2026-11-19T10:00:21Z gate: FAILED at lint\r\n"

	want := GateRun{SetupS: 16, FailedCheck: "lint"}
	if got := ParseGateRunLog(log); !reflect.DeepEqual(got, want) {
		t.Errorf("ParseGateRunLog() = %+v, want %+v", got, want)
	}
}

// TestParseGateRunLogFailed reads a failed gate's verdict: the wall comes from the line and passed
// is false.
func TestParseGateRunLogFailed(t *testing.T) {
	t.Parallel()
	log := "2026-11-19T10:00:00Z " + runnerTaskLine + "\r\n" +
		"2026-11-19T10:00:03Z lint: golangci-lint run\r\n" +
		"2026-11-19T10:00:05Z gate: build (go build ./...)\r\n" +
		"2026-11-19T10:00:09Z gate: unit tier (every package)\r\n" +
		"2026-11-19T10:02:28Z gate: FAILED at unit tier (Go suite, exit 1) after 139s wall\r\n"

	want := GateRun{SetupS: 3, LintS: 2, BuildS: 4, UnitWallS: 139, FailedCheck: "unit tier"}
	if got := ParseGateRunLog(log); !reflect.DeepEqual(got, want) {
		t.Errorf("ParseGateRunLog() = %+v, want %+v", got, want)
	}
}

// TestParseGateRunLogNamesTheFailedCheck: a FAILED line's stage is FailedCheck, without its
// parenthetical detail and tail; a lint failure names the target on its make Error line.
func TestParseGateRunLogNamesTheFailedCheck(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, log, want string }{
		{"unit tier", "2026-11-19T10:02:28Z gate: FAILED at unit tier (Go suite, exit 1) after 139s wall\n", "unit tier"},
		{"errbranch", "2026-11-19T10:02:28Z gate: FAILED at errbranch\n", "errbranch"},
		{"testwaits", "2026-11-19T10:02:28Z gate: FAILED at testwaits\n", "testwaits"},
		{"build", "2026-11-19T10:02:28Z gate: FAILED at build\n", "build"},
		{"FAILED line beats make's Error line", "2026-11-19T10:02:28Z gate: FAILED at unit tier (Go suite, exit 1) after 139s wall\n2026-11-19T10:02:29Z make: *** [Makefile:290: gate] Error 1\n", "unit tier"},
		{"lint", "2026-11-19T10:00:21Z make: *** [Makefile:328: lint] Error 1\n", "lint"},
		{"FAILED line with no stage names none", "2026-11-19T10:02:28Z gate: FAILED at \n", ""},
		{"malformed make Error line names none", "2026-11-19T10:00:21Z make: *** [Makefile:lint] Error 1\n", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ParseGateRunLog(tc.log).FailedCheck; got != tc.want {
				t.Errorf("FailedCheck = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestParseGateRunLogPartial: a log whose markers are missing, untimed or out of order parses to
// the record its remaining markers allow, with no error. Each row drives one refusal path.
func TestParseGateRunLogPartial(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		log  string
		want GateRun
	}{
		{name: "empty log", log: "", want: GateRun{}},
		{name: "no gate markers", log: "2026-11-19T10:00:00Z go test ./internal/land\r\n", want: GateRun{}},
		{name: "markers without a timestamp", log: runnerTaskLine + "\nlint: x\ngate: build\ngate: unit tier\ngate: PASSED in 139s wall\n", want: GateRun{}},
		{name: "marker after an untimed first word", log: "run gate: PASSED in 139s wall\n", want: GateRun{}},
		{name: "lint and build with no task line", log: "2026-11-19T10:00:03Z lint: x\n2026-11-19T10:00:05Z gate: build\n", want: GateRun{LintS: 2}},
		{name: "task with no lint line", log: "2026-11-19T10:00:00Z " + runnerTaskLine + "\n", want: GateRun{}},
		{
			name: "received task without the Runner prefix",
			log: "2026-11-19T10:00:00Z the runner received task 20031 of job gate\n" +
				"2026-11-19T10:00:16Z lint: x\n",
			want: GateRun{},
		},
		{
			name: "Runner line that received no task",
			log: "2026-11-19T10:00:00Z Runner 14b9572a-0fbc-4368-ac6b-63af30a5f49c (version:v13.2.0) starting job gate\n" +
				"2026-11-19T10:00:16Z lint: x\n",
			want: GateRun{},
		},
		{
			name: "lint before the task line",
			log: "2026-11-19T10:00:05Z " + runnerTaskLine + "\n" +
				"2026-11-19T10:00:00Z lint: x\n" +
				"2026-11-19T10:00:05Z gate: build\n" +
				"2026-11-19T10:00:09Z gate: unit tier\n",
			want: GateRun{LintS: 5, BuildS: 4},
		},
		{name: "failed verdict with no wall", log: "2026-11-19T10:00:00Z gate: FAILED at build\n", want: GateRun{FailedCheck: "build"}},
		{name: "wall too large for a float", log: "2026-11-19T10:00:00Z gate: PASSED in " + strings.Repeat("9", 400) + "s wall\n", want: GateRun{Passed: true}},
		{name: "tier line without a verdict", log: "2026-11-19T10:02:00Z tierwall: tier 12s bar 90s\n", want: GateRun{}},
		{name: "tier line with a non-numeric wall", log: "2026-11-19T10:02:00Z tierwall: tier xs bar 90s OK\n", want: GateRun{}},
		{name: "tier line with a non-numeric bar", log: "2026-11-19T10:02:00Z tierwall: tier 12s bar ys OK\n", want: GateRun{}},
		{name: "tier wall too large for a float", log: "2026-11-19T10:02:00Z tierwall: tier " + strings.Repeat("9", 400) + "s bar 90s OK\n", want: GateRun{}},
		{name: "cpus line missing its cgroup", log: "2026-11-19T10:02:00Z tierwall: cpus: NumCPU=16 GOMAXPROCS=12\n", want: GateRun{}},
		{name: "cpus count too large for an int", log: "2026-11-19T10:02:00Z tierwall: cpus: NumCPU=" + strings.Repeat("9", 400) + " GOMAXPROCS=12 cgroup=max\n", want: GateRun{}},
		{name: "procs count too large for an int", log: "2026-11-19T10:02:00Z tierwall: cpus: NumCPU=16 GOMAXPROCS=" + strings.Repeat("9", 400) + " cgroup=max\n", want: GateRun{}},
		{name: "two fields whose seconds do not parse", log: "2026-11-19T10:02:00Z tierwall: example.test/a slows\n", want: GateRun{}},
		{name: "slow test line outside the slow block", log: "2026-11-19T10:02:00Z tierwall:   example.test/a TestEarly 6s\n", want: GateRun{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ParseGateRunLog(tc.log); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ParseGateRunLog() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestParseGateRunLogTierwall reads the tierwall report a gate job log carries: one line per
// package slowest first, the slow tests under their package, the tier line against its bar and
// the cpus line. The phases and WARNING lines between them are neither packages nor slow tests,
// and a slow-test-shaped line after the block closed is not one either.
func TestParseGateRunLogTierwall(t *testing.T) {
	t.Parallel()
	log := "2026-11-19T10:02:00Z tierwall: example.test/a 12.5s\r\n" +
		"2026-11-19T10:02:00Z tierwall: example.test/b 9.5s\r\n" +
		"2026-11-19T10:02:00Z tierwall: example.test/c 0.1s\r\n" +
		"2026-11-19T10:02:00Z tierwall: slow tests\r\n" +
		"2026-11-19T10:02:00Z tierwall:   example.test/a TestAlso 6s\r\n" +
		"2026-11-19T10:02:00Z tierwall:   example.test/b TestSlow 9.5s\r\n" +
		"2026-11-19T10:02:00Z tierwall: phases example.test/a serial 6s parallel 6.5s\r\n" +
		"2026-11-19T10:02:00Z tierwall:   example.test/c TestLate 1s\r\n" +
		"2026-11-19T10:02:00Z tierwall: WARNING package example.test/a is 42 percent of the tier wall (12.5s of 29.3s)\r\n" +
		"2026-11-19T10:02:00Z tierwall: tier 29.3s bar 90s OK\r\n" +
		"2026-11-19T10:02:00Z tierwall: host: at=start load1=11.3 loop=98ms\r\n" +
		"2026-11-19T10:02:00Z tierwall: host: at=start probe failed\r\n" +
		"2026-11-19T10:02:00Z tierwall: host: at=end load1=unavailable loop=104ms\r\n" +
		"2026-11-19T10:02:00Z tierwall: cpus: NumCPU=16 GOMAXPROCS=12 cgroup=max 100000\r\n"

	want := GateRun{
		TierS: 29.3, TierBarS: 90,
		PolePkg: "example.test/a", PoleS: 12.5, PackageCount: 3,
		Packages: []GateRunPackage{
			{Pkg: "example.test/a", S: 12.5},
			{Pkg: "example.test/b", S: 9.5},
			{Pkg: "example.test/c", S: 0.1},
		},
		SlowTests: []GateRunTest{
			{Pkg: "example.test/a", Test: "TestAlso", S: 6},
			{Pkg: "example.test/b", Test: "TestSlow", S: 9.5},
		},
		NumCPU: 16, GOMAXPROCS: 12, Cgroup: "max 100000",
	}
	if got := ParseGateRunLog(log); !reflect.DeepEqual(got, want) {
		t.Errorf("ParseGateRunLog() = %+v, want %+v", got, want)
	}
}

// TestParseGateRunLogVet reads the integration vet's report line: its wall is a Go duration, so
// "1m5.8s" is 65.8 seconds. The vet's other lines, a duration that does not parse and a negative
// wall leave VetS zero, and so does a log without the line.
func TestParseGateRunLogVet(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, log string
		want      float64
	}{
		{
			name: "sub-minute wall",
			log:  "2026-11-19T10:02:40Z " + vetsummary.Line(79, 2, 12300*time.Millisecond) + "\r\n",
			want: 12.3,
		},
		{
			name: "minute and seconds",
			log:  "2026-11-19T10:02:40Z " + vetsummary.Line(79, 2, 65800*time.Millisecond) + "\n",
			want: 65.8,
		},
		{
			name: "no vet line",
			log:  "2026-11-19T10:02:40Z gate: PASSED in 139s wall\n",
			want: 0,
		},
		{
			name: "failed vet",
			log:  "2026-11-19T10:02:40Z integration vet: FAILED in 1 of 2 modules after 12.3s\n",
			want: 0,
		},
		{
			name: "vet selection error",
			log:  "2026-11-19T10:02:40Z integration vet: no package under . adds files with the integration tag; the selection or -root is wrong\n",
			want: 0,
		},
		{
			name: "line missing the module count",
			log:  "2026-11-19T10:02:40Z integration vet: 79 packages type-check with -tags integration in 12.3s\n",
			want: 0,
		},
		{
			name: "duration that is not a duration",
			log:  "2026-11-19T10:02:40Z integration vet: 79 packages in 2 modules type-check with -tags integration in soon\n",
			want: 0,
		},
		{
			name: "duration with no unit",
			log:  "2026-11-19T10:02:40Z integration vet: 79 packages in 2 modules type-check with -tags integration in 12\n",
			want: 0,
		},
		{
			name: "negative duration",
			log:  "2026-11-19T10:02:40Z integration vet: 79 packages in 2 modules type-check with -tags integration in -5s\n",
			want: 0,
		},
		{
			name: "vet line without a timestamp",
			log:  "integration vet: 79 packages in 2 modules type-check with -tags integration in 12.3s\n",
			want: 0,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ParseGateRunLog(tc.log).VetS; got != tc.want {
				t.Errorf("VetS = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestParseGateRunLogVetJSON: the vet wall a parsed log carries reaches the record's JSON as
// vet_s, the key gate-runs.jsonl holds.
func TestParseGateRunLogVetJSON(t *testing.T) {
	t.Parallel()
	log := "2026-11-19T10:02:40Z " + vetsummary.Line(79, 2, 65800*time.Millisecond) + "\n"
	b, err := json.Marshal(ParseGateRunLog(log))
	if err != nil {
		t.Fatalf("marshal gate run: %v", err)
	}
	var rec map[string]any
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatalf("unmarshal gate run: %v", err)
	}
	if got, ok := rec["vet_s"]; !ok || got != 65.8 {
		t.Errorf("record vet_s = %v (present %v), want 65.8", got, ok)
	}
}

// TestGateRunSlowTestsDropped: a row's slow_tests_dropped key decodes into SlowTestsDropped and
// marshals back under the same key; a row without the key decodes to 0.
func TestGateRunSlowTestsDropped(t *testing.T) {
	t.Parallel()
	var run GateRun
	if err := json.Unmarshal([]byte(`{"slow_tests_dropped":7}`), &run); err != nil {
		t.Fatalf("unmarshal gate run: %v", err)
	}
	if run.SlowTestsDropped != 7 {
		t.Errorf("SlowTestsDropped = %d, want 7", run.SlowTestsDropped)
	}
	b, err := json.Marshal(run)
	if err != nil {
		t.Fatalf("marshal gate run: %v", err)
	}
	var rec map[string]any
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatalf("unmarshal marshalled gate run: %v", err)
	}
	if got, ok := rec["slow_tests_dropped"]; !ok || got != float64(7) {
		t.Errorf("marshalled slow_tests_dropped = %v (present %v), want 7: %s", got, ok, b)
	}

	var none GateRun
	if err := json.Unmarshal([]byte(`{"sha":"abc"}`), &none); err != nil {
		t.Fatalf("unmarshal gate run without the key: %v", err)
	}
	if none.SlowTestsDropped != 0 {
		t.Errorf("SlowTestsDropped without the key = %d, want 0", none.SlowTestsDropped)
	}
}

// TestParseGateRunLogOverAndCached reads an OVER tier line and counts the packages go test served
// from its result cache: a timed ok line is not one.
func TestParseGateRunLogOverAndCached(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, log string
		want      GateRun
	}{
		{"tier over its bar", "2026-11-19T10:02:00Z tierwall: tier 115.1s bar 90s OVER\r\n", GateRun{TierS: 115.1, TierBarS: 90, Over: true}},
		{"two cached packages", "2026-11-19T10:02:00Z ok  \texample.test/a\t(cached)\r\n" +
			"2026-11-19T10:02:00Z ok  \texample.test/b\t(cached)\r\n" +
			"2026-11-19T10:02:00Z ok  \texample.test/c\t0.412s\r\n", GateRun{CachedPkgs: 2}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ParseGateRunLog(tc.log); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ParseGateRunLog() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestParseGateRunLogCountsCachedSeries: a tierwall series package line marked cached counts with
// the plain "(cached)" ok lines, since the root module's unit tier writes JSON rather than those
// lines.
func TestParseGateRunLogCountsCachedSeries(t *testing.T) {
	t.Parallel()
	line := func(msg string) string { return "2026-11-19T10:02:00Z tierwall-series: " + msg + "\r\n" }
	log := line(`{"ts":"2026-11-19T10:01:00Z","run":"r1","pkg":"example.test/a","result":"ok","cached":true}`) +
		line(`{"pkg":"example.test/b","result":"ok"}`) +
		"2026-11-19T10:02:00Z ok  \texample.test/c\t(cached)\r\n"
	if got := ParseGateRunLog(log).CachedPkgs; got != 2 {
		t.Errorf("CachedPkgs = %d, want 2: the cached series line counts with the plain cached line", got)
	}
	for _, tc := range []struct{ name, msg string }{
		{"a test's timing line", `{"kind":"test","tier":"unit","package":"example.test/a","test":"TestA","elapsed_ms":900}`},
		{"a test line carrying a pkg", `{"pkg":"example.test/b","test":"TestB","cached":true}`},
		{"an uncached package line", `{"pkg":"example.test/c","result":"ok"}`},
		{"a line with no pkg", `{"cached":true}`},
		{"a line that does not parse", `{"cached":true,"pkg":"example.test/d","test":5}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ParseGateRunLog(line(tc.msg)).CachedPkgs; got != 0 {
				t.Errorf("CachedPkgs = %d, want 0", got)
			}
		})
	}
}

// TestParseGateRunLogLoad1: the first series load1 at or above zero sets Load1; a negative, missing
// or unparsable one leaves it nil, a zero is kept, and a row with no reading omits load1 from JSON.
func TestParseGateRunLogLoad1(t *testing.T) {
	t.Parallel()
	line := func(msg string) string { return "2026-11-19T10:02:00Z tierwall-series: " + msg + "\r\n" }
	tests := []struct{ name, log, want string }{
		{"a series reading", line(`{"pkg":"example.test/a","result":"ok","load1":35.93}`), "35.93"},
		{"the first reading is kept", line(`{"pkg":"example.test/a","load1":35.93}`) + line(`{"pkg":"example.test/b","load1":12.5}`), "35.93"},
		{"a negative reading", line(`{"pkg":"example.test/a","load1":-1}`), "nil"},
		{"a zero reading", line(`{"pkg":"example.test/a","load1":0}`), "0"},
		{"no reading", line(`{"pkg":"example.test/a","result":"ok"}`), "nil"},
		{"a reading that does not parse", line(`{"pkg":"example.test/a","load1":"high"}`), "nil"},
		{"no series line", "2026-11-19T10:02:00Z gate: PASSED in 139s wall\r\n", "nil"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := ParseGateRunLog(tc.log)
			got := "nil"
			if run.Load1 != nil {
				got = strconv.FormatFloat(*run.Load1, 'g', -1, 64)
			}
			if got != tc.want {
				t.Errorf("Load1 = %s, want %s", got, tc.want)
			}
			b, err := json.Marshal(run)
			if err != nil {
				t.Fatalf("marshal gate run: %v", err)
			}
			if has := strings.Contains(string(b), `"load1"`); has != (tc.want != "nil") {
				t.Errorf("load1 in JSON = %v, want %v: %s", has, tc.want != "nil", b)
			}
		})
	}
}

// TestParseGateRunLogKeepsTheSlowestPackages: a row stores the gateRunPackagesKept slowest
// packages, slowest first with equal seconds in stream order, and the count of all of them. The
// pole is read from the full list before the cut, so the 25th package in stream order, outside
// the first 20, is still the pole and heads the kept list.
func TestParseGateRunLogKeepsTheSlowestPackages(t *testing.T) {
	t.Parallel()
	var log strings.Builder
	line := func(i int, s string) {
		log.WriteString("2026-11-19T10:02:00Z tierwall: example.test/p" + strconv.Itoa(i) + " " + s + "s\n")
	}
	for i := 1; i <= 30; i++ {
		switch {
		case i == 25:
			line(i, "50")
		case i <= 14:
			line(i, strconv.Itoa(40-i)) // 39 down to 26: distinct, all slower than the ties
		default:
			line(i, "0.5") // 16 packages tied at 0.5s: the first five in stream order are kept
		}
	}
	got := ParseGateRunLog(log.String())
	if got.PackageCount != 30 {
		t.Errorf("PackageCount = %d, want 30", got.PackageCount)
	}
	if got.PolePkg != "example.test/p25" || got.PoleS != 50 {
		t.Errorf("pole = %s %v, want example.test/p25 50: it is read before the cut", got.PolePkg, got.PoleS)
	}
	var names []string
	for _, p := range got.Packages {
		names = append(names, strings.TrimPrefix(p.Pkg, "example.test/"))
	}
	want := []string{"p25", "p1", "p2", "p3", "p4", "p5", "p6", "p7", "p8", "p9", "p10", "p11", "p12", "p13", "p14", "p15", "p16", "p17", "p18", "p19"}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("kept packages = %v, want the 20 slowest, ties in stream order: %v", names, want)
	}

	small := ParseGateRunLog("2026-11-19T10:02:00Z tierwall: example.test/a 1s\n2026-11-19T10:02:00Z tierwall: example.test/b 2s\n")
	if small.PackageCount != 2 || len(small.Packages) != 2 || small.Packages[0].Pkg != "example.test/b" {
		t.Errorf("a tier of 2 = count %d, packages %+v, want both kept slowest first", small.PackageCount, small.Packages)
	}
}

// TestParseGateRunLogBoundsTheText: the text fields of a row are log text, so a hostile or corrupt
// log must not be copied in uncapped. Each keeps at most 256 bytes, cut on a rune boundary, so a
// 1 MiB line costs a bounded row and the kept text stays valid UTF-8.
func TestParseGateRunLogBoundsTheText(t *testing.T) {
	t.Parallel()
	big := "2026-11-19T10:02:00Z tierwall: cpus: NumCPU=16 GOMAXPROCS=12 cgroup=" +
		strings.Repeat("€", 350000) + "\n" // 1.05 MB of 3-byte runes
	if got := ParseGateRunLog(big).Cgroup; len(got) > 256 || !utf8.ValidString(got) {
		t.Errorf("Cgroup from a 1 MiB line = %d bytes (valid UTF-8 %v), want at most 256 and valid", len(got), utf8.ValidString(got))
	}

	// One token of exactly n bytes ending in a 3-byte rune, in every text field. The 257-byte
	// token's rune starts at byte 254, so it crosses the 256-byte cap and is dropped whole.
	tests := []struct{ n, kept int }{{255, 255}, {256, 256}, {257, 254}}
	for _, tc := range tests {
		token := strings.Repeat("a", tc.n-3) + "€"
		log := "2026-11-19T10:02:00Z tierwall: cpus: NumCPU=16 GOMAXPROCS=12 cgroup=" + token + "\n" +
			"2026-11-19T10:02:00Z tierwall: " + token + " 5s\n" +
			"2026-11-19T10:02:00Z tierwall: slow tests\n" +
			"2026-11-19T10:02:00Z tierwall:   " + token + " " + token + " 3s\n"
		got := ParseGateRunLog(log)
		want := token[:tc.kept]
		if got.Cgroup != want {
			t.Errorf("%d-byte cgroup = %q, want %q", tc.n, got.Cgroup, want)
		}
		if got.PolePkg != want {
			t.Errorf("%d-byte pole = %q, want %q", tc.n, got.PolePkg, want)
		}
		if len(got.Packages) != 1 || got.Packages[0].Pkg != want {
			t.Fatalf("%d-byte packages = %+v, want one %q", tc.n, got.Packages, want)
		}
		if len(got.SlowTests) != 1 || got.SlowTests[0].Pkg != want || got.SlowTests[0].Test != want {
			t.Fatalf("%d-byte slow tests = %+v, want one %q/%q", tc.n, got.SlowTests, want, want)
		}
		if !utf8.ValidString(got.Cgroup) || !utf8.ValidString(got.PolePkg) ||
			!utf8.ValidString(got.Packages[0].Pkg) || !utf8.ValidString(got.SlowTests[0].Test) {
			t.Errorf("%d-byte row kept invalid UTF-8", tc.n)
		}
	}
}

// slowTestsLog is a tierwall report of n slow tests, example.test/p1..pn named Test1..Testn in
// log order, so the cap boundary tests share one builder.
func slowTestsLog(n int) string {
	var b strings.Builder
	b.WriteString("2026-11-19T10:02:00Z tierwall: slow tests\n")
	for i := 1; i <= n; i++ {
		s := strconv.Itoa(i)
		b.WriteString("2026-11-19T10:02:00Z tierwall:   example.test/p" + s + " Test" + s + " 1s\n")
	}
	return b.String()
}

// TestParseGateRunLogSlowTestsFarOverTheCap: a log of 5,000 slow tests, far past
// gateRunSlowTestsMax, keeps the first gateRunSlowTestsMax in log order and counts the other
// 4,800 into SlowTestsDropped, so a report that size costs a bounded row.
func TestParseGateRunLogSlowTestsFarOverTheCap(t *testing.T) {
	t.Parallel()

	got := ParseGateRunLog(slowTestsLog(5000))
	if len(got.SlowTests) != gateRunSlowTestsMax {
		t.Fatalf("SlowTests = %d, want %d", len(got.SlowTests), gateRunSlowTestsMax)
	}
	if got.SlowTestsDropped != 4800 {
		t.Errorf("SlowTestsDropped = %d, want 4800", got.SlowTestsDropped)
	}
	first, last := got.SlowTests[0], got.SlowTests[gateRunSlowTestsMax-1]
	if first.Pkg != "example.test/p1" || first.Test != "Test1" {
		t.Errorf("first slow test = %+v, want example.test/p1 Test1", first)
	}
	if last.Pkg != "example.test/p200" || last.Test != "Test200" {
		t.Errorf("last kept slow test = %+v, want example.test/p200 Test200", last)
	}
}

// TestParseGateRunLogSlowTestsUnderCap: a log with 199 slow tests, under the cap, and one with 200,
// at it, keeps every test in log order and reports SlowTestsDropped 0. Only a test past
// gateRunSlowTestsMax is dropped; a cap lowered to 199 turns the 200 row red.
func TestParseGateRunLogSlowTestsUnderCap(t *testing.T) {
	t.Parallel()
	tests := []struct{ n int }{{199}, {200}}
	for _, tc := range tests {
		t.Run(strconv.Itoa(tc.n), func(t *testing.T) {
			t.Parallel()

			got := ParseGateRunLog(slowTestsLog(tc.n))
			if len(got.SlowTests) != tc.n {
				t.Fatalf("SlowTests = %d, want all %d", len(got.SlowTests), tc.n)
			}
			if got.SlowTestsDropped != 0 {
				t.Errorf("SlowTestsDropped = %d, want 0", got.SlowTestsDropped)
			}
			last := strconv.Itoa(tc.n)
			if l := got.SlowTests[tc.n-1]; l.Pkg != "example.test/p"+last || l.Test != "Test"+last {
				t.Errorf("last slow test = %+v, want example.test/p%s Test%s", l, last, last)
			}
		})
	}
}

// TestParseGateRunLogSlowTestsOneOverTheCap: a log with one slow test past gateRunSlowTestsMax
// keeps the first gateRunSlowTestsMax in log order and reports SlowTestsDropped 1.
func TestParseGateRunLogSlowTestsOneOverTheCap(t *testing.T) {
	t.Parallel()

	got := ParseGateRunLog(slowTestsLog(gateRunSlowTestsMax + 1))
	if len(got.SlowTests) != gateRunSlowTestsMax {
		t.Fatalf("SlowTests = %d, want %d", len(got.SlowTests), gateRunSlowTestsMax)
	}
	if got.SlowTestsDropped != 1 {
		t.Errorf("SlowTestsDropped = %d, want 1", got.SlowTestsDropped)
	}
	last := strconv.Itoa(gateRunSlowTestsMax)
	if l := got.SlowTests[gateRunSlowTestsMax-1]; l.Pkg != "example.test/p"+last || l.Test != "Test"+last {
		t.Errorf("last kept slow test = %+v, want example.test/p%s Test%s", l, last, last)
	}
}

// TestParseGateRunLogChecks reads the branch checks' timings: "gate: check <name> <seconds>s"
// adds one entry, a name is cut like the other copied text, the first line for a name wins, and
// a malformed, overflowing or past-the-cap line adds nothing. A record with no checks omits the
// field from its JSON.
func TestParseGateRunLogChecks(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, log string
		want      map[string]float64
	}{
		{"two checks", "2026-11-19T10:02:00Z gate: check gomod-rationale 7s\r\n" +
			"2026-11-19T10:02:00Z gate: check err_branch 2s\n",
			map[string]float64{"gomod-rationale": 7, "err_branch": 2}},
		{"repeated name keeps the first", "2026-11-19T10:02:00Z gate: check unwired 4s\n" +
			"2026-11-19T10:02:00Z gate: check unwired 9s\n", map[string]float64{"unwired": 4}},
		{"name cut like other text", "2026-11-19T10:02:00Z gate: check " + strings.Repeat("a", 300) + " 1s\n",
			map[string]float64{strings.Repeat("a", gateRunTextMax): 1}},
		{"word after the seconds", "2026-11-19T10:02:00Z gate: check machinecheck 2s extra\n", nil},
		{"seconds too large", "2026-11-19T10:02:00Z gate: check machinecheck " + strings.Repeat("9", 400) + "s\n", nil},
		{"no check line", "2026-11-19T10:00:00Z lint: x\n", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := ParseGateRunLog(tc.log)
			if !reflect.DeepEqual(run.Checks, tc.want) {
				t.Errorf("Checks = %v, want %v", run.Checks, tc.want)
			}
			b, err := json.Marshal(run)
			if err != nil {
				t.Fatalf("marshal gate run: %v", err)
			}
			if has := strings.Contains(string(b), `"checks"`); has != (len(tc.want) > 0) {
				t.Errorf("checks in JSON = %v, want %v: %s", has, len(tc.want) > 0, b)
			}
		})
	}

	var many strings.Builder
	for i := 1; i <= gateRunChecksKept+1; i++ {
		many.WriteString("2026-11-19T10:02:00Z gate: check check" + strconv.Itoa(i) + " 1s\n")
	}
	if all := ParseGateRunLog(many.String()).Checks; len(all) != gateRunChecksKept || all["check33"] != 0 {
		t.Errorf("Checks from %d names = %d entries, check33 = %v, want the first %d",
			gateRunChecksKept+1, len(all), all["check33"], gateRunChecksKept)
	}
}

// TestParseGateRunLogPrintOnlyCounts: the redbase and errbranch print-only counts survive a JSON
// round trip; absent or overflowing lines leave nil, zero is kept, and the first matching line wins.
func TestParseGateRunLogPrintOnlyCounts(t *testing.T) {
	t.Parallel()
	const ts = "2026-11-19T10:05:00Z "
	line := func(format string, a ...any) string { return ts + fmt.Sprintf(format, a...) + "\r\n" }
	const (
		passF  = "redbase: 2 new or changed test(s) in 2 package(s), %s passing without the change"
		noResF = "redbase: %s of 2 red test(s) had no result on base: a/a_test.go:5 TestA"
		ebF    = "errbranch: would judge %s added return call(...) site(s), %s not driven (print only)"
	)
	tests := []struct {
		name, log string
		want      [4]*int
	}{
		{"three lines", line(passF, "3") + line(noResF, "1") + line(ebF, "4", "2"), [4]*int{ptrTo(3), ptrTo(1), ptrTo(4), ptrTo(2)}},
		{"none", ts + "gate: PASSED in 139s wall\r\n", [4]*int{}},
		{"zero then a second copy", line(passF, "0") + line(passF, "3") + line(noResF, "0") + line(noResF, "8") + line(ebF, "0", "0") + line(ebF, "7", "5"), [4]*int{ptrTo(0), ptrTo(0), ptrTo(0), ptrTo(0)}},
		{"too large changes nothing", line(passF, "3") + line(passF, "99999999999999999999") + line(noResF, "1") + line(noResF, "99999999999999999999") + line(ebF, "4", "2") + line(ebF, "99999999999999999999", "5"), [4]*int{ptrTo(3), ptrTo(1), ptrTo(4), ptrTo(2)}},
		{"too large first leaves nil", line(passF, "99999999999999999999") + line(noResF, "99999999999999999999") + line(ebF, "99999999999999999999", "4") + line(passF, "3") + line(noResF, "1") + line(ebF, "4", "2"), [4]*int{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, err := json.Marshal(ParseGateRunLog(tc.log))
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var got GateRun
			if err := json.Unmarshal(b, &got); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			counts := [4]*int{got.RedBasePassing, got.RedBaseNoResult, got.ReturnCallSites, got.ReturnCallNotDriven}
			if !reflect.DeepEqual(counts, tc.want) {
				t.Errorf("counts not as wanted in JSON %s", b)
			}
		})
	}
}
