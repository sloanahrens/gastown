package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fixedHost is the seam run reads outside the stream: one fixed clock, no
// load, no town, an environment with no CI variable, real files under the
// test's own temporary directory, and a fixed 16 CPUs with no cgroup quota
// file, so no test reads the host.
func fixedHost() host {
	return host{
		now:      func() time.Time { return time.Date(2026, 11, 1, 14, 42, 0, 0, time.UTC) },
		load1:    func() (float64, bool) { return 0, false },
		loop:     func() time.Duration { return 0 },
		town:     func() string { return "" },
		mkdir:    func(string) error { return nil },
		open:     openAppend,
		numCPU:   func() int { return 16 },
		maxProcs: func() int { return 16 },
		readFile: func(string) ([]byte, error) { return nil, fs.ErrNotExist },
		env:      func(string) string { return "" },
	}
}

// runFile feeds a canned go test -json stream from testdata through run, the
// way the Makefile target feeds a real one through stdin, and returns the
// exit code with what run wrote on both streams.
func runFile(t *testing.T, name string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	return runFileWith(t, name, fixedHost(), args...)
}

// runFileWith runs runFile's stream against a test's own host seam, for a case
// that carries a load reading or stamps a stream with no timestamps.
func runFileWith(t *testing.T, name string, h host, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	var out, errOut bytes.Buffer
	code = run(args, f, &out, &errOut, h)
	return code, out.String(), errOut.String()
}

// TestReport_PrintsEveryPackageSlowestFirstThenTheTier pins the report's
// shape on a stream where nothing failed: one line per package that reported
// pass or fail, slowest first, then the tier's own wall against the bar. The
// packages that only skipped — a test skipped by name, a package with no test
// files — earn no line, and no passing test's output reaches stdout.
func TestReport_PrintsEveryPackageSlowestFirstThenTheTier(t *testing.T) {
	t.Parallel()
	code, stdout, stderr := runFile(t, "pass.jsonl")
	if code != 0 {
		t.Errorf("exit code = %d, want 0: an all-pass stream is go test's verdict even over the bar", code)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want nothing", stderr)
	}
	want := strings.Join([]string{
		"tierwall: github.com/steveyegge/gastown/internal/cmd 203.4s",
		"tierwall: github.com/steveyegge/gastown/internal/git 22.7s",
		"tierwall: github.com/steveyegge/gastown/internal/tmux 19s",
		"tierwall: github.com/steveyegge/gastown/internal/slot 0.1s",
		"tierwall: tier 245.6s bar 90s OVER",
		"tierwall: WARNING package github.com/steveyegge/gastown/internal/cmd is 82 percent of the tier wall (203.4s of 245.6s)",
		"tierwall: host: at=end load1=unavailable loop=0ms",
		"tierwall: cpus: NumCPU=16 GOMAXPROCS=16 cgroup=unreadable",
		"",
	}, "\n")
	if stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
}

// TestReport_FailingStreamKeepsTheFailureAndExitsOne pins what a red tier
// prints: the failing test's own lines and the failing package's, the
// compiler errors of a package that did not build, and nothing from the tests
// that passed. The exit code is go test's verdict, so the caller's pipefail
// and make both see red.
func TestReport_FailingStreamKeepsTheFailureAndExitsOne(t *testing.T) {
	t.Parallel()
	code, stdout, stderr := runFile(t, "fail.jsonl")
	if code != 1 {
		t.Errorf("exit code = %d, want 1: a FAIL event is go test's verdict", code)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want nothing", stderr)
	}
	want := strings.Join([]string{
		"=== RUN   TestLandFails",
		"    land_test.go:44: the landing record has no gate result",
		"    land_test.go:45: want ok, got red",
		"--- FAIL: TestLandFails (0.00s)",
		"FAIL",
		"FAIL\tgithub.com/steveyegge/gastown/internal/daemon\t40.000s",
		"FAIL\tgithub.com/steveyegge/gastown/internal/broken [build failed]",
		"# github.com/steveyegge/gastown/internal/broken [github.com/steveyegge/gastown/internal/broken.test]",
		"internal/broken/broken_test.go:8:2: undefined: landRecord",
		"tierwall: github.com/steveyegge/gastown/internal/daemon 40s",
		"tierwall: github.com/steveyegge/gastown/internal/notify 39.2s",
		"tierwall: github.com/steveyegge/gastown/internal/broken 0s",
		"tierwall: tier 40.6s bar 90s OK",
		"tierwall: WARNING package github.com/steveyegge/gastown/internal/daemon is 98 percent of the tier wall (40s of 40.6s)",
		"tierwall: WARNING package github.com/steveyegge/gastown/internal/notify is 96 percent of the tier wall (39.2s of 40.6s)",
		"tierwall: host: at=end load1=unavailable loop=0ms",
		"tierwall: cpus: NumCPU=16 GOMAXPROCS=16 cgroup=unreadable",
		"",
	}, "\n")
	if stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
}

// TestReport_CrashedStreamDropsThePausedTestsMarkers: a binary that died with
// three tests paused prints the panic of the test that ran, not their markers.
func TestReport_CrashedStreamDropsThePausedTestsMarkers(t *testing.T) {
	t.Parallel()
	code, stdout, _ := runFile(t, "crash.jsonl")
	if code != 1 {
		t.Errorf("exit code = %d, want 1: a FAIL event is go test's verdict", code)
	}
	for _, want := range []string{"panic: runtime error", "goroutine 19 [running]:"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q", want)
		}
	}
	if strings.Contains(stdout, "=== PAUSE") {
		t.Errorf("stdout holds a PAUSE marker, want none")
	}
}

// TestReport_BarIsALabelAndMaxWallIsTheFailure pins the two knobs apart:
// -bar moves the OK/OVER label and fails nothing, and -max-wall is what turns
// an over-bar run red, with exit 3 so a caller can tell the wall from a test
// failure.
func TestReport_BarIsALabelAndMaxWallIsTheFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args []string
		want int
		line string
	}{
		{name: "bar under the tier only relabels", args: []string{"-bar", "45s"}, want: 0, line: "tierwall: tier 245.6s bar 45s OVER"},
		{name: "bar over the tier relabels the other way", args: []string{"-bar", "300s"}, want: 0, line: "tierwall: tier 245.6s bar 300s OK"},
		{name: "no max-wall fails nothing", args: nil, want: 0, line: "tierwall: tier 245.6s bar 90s OVER"},
		{name: "max-wall under the tier exits 3", args: []string{"-max-wall", "90s"}, want: 3, line: "tierwall: tier 245.6s bar 90s OVER"},
		{name: "max-wall over the tier exits 0", args: []string{"-max-wall", "300s"}, want: 0, line: "tierwall: tier 245.6s bar 90s OVER"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, stdout, _ := runFile(t, "pass.jsonl", tc.args...)
			if code != tc.want {
				t.Errorf("exit code = %d, want %d", code, tc.want)
			}
			if !strings.Contains(stdout, tc.line+"\n") {
				t.Errorf("stdout = %q, want it to hold %q", stdout, tc.line)
			}
		})
	}
}

// TestReport_MaxWallBoundary pins the -max-wall comparison at its edge: a tier
// exactly at the wall is not over it, and a tier a millisecond past it is. The
// stream runs exactly one minute, so the two rows sit one millisecond apart.
// Mutation: compare with >=, and the equal row exits 3.
func TestReport_MaxWallBoundary(t *testing.T) {
	t.Parallel()
	const stream = `{"Time":"2026-11-01T14:00:00Z","Action":"start","Package":"example.com/fx/a"}
{"Time":"2026-11-01T14:01:00Z","Action":"pass","Package":"example.com/fx/a","Elapsed":60}
`
	for _, tc := range []struct {
		name    string
		maxWall string
		want    int
	}{
		{name: "a tier equal to the wall is not over", maxWall: "60s", want: 0},
		{name: "a tier a millisecond over the wall exits 3", maxWall: "59.999s", want: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out, errOut bytes.Buffer
			code := run([]string{"-max-wall", tc.maxWall}, strings.NewReader(stream), &out, &errOut, fixedHost())
			if code != tc.want {
				t.Errorf("exit code = %d, want %d", code, tc.want)
			}
			if want := "tierwall: tier 60s bar 90s OK\n"; !strings.Contains(out.String(), want) {
				t.Errorf("stdout = %q, want it to hold %q", out.String(), want)
			}
		})
	}
}

// TestReport_MaxWallDoesNotOutrankATestFailure pins the precedence: -max-wall
// is a request about wall time, and a run whose tests failed is red for the
// reason go test gave, not for the wall.
func TestReport_MaxWallDoesNotOutrankATestFailure(t *testing.T) {
	t.Parallel()
	code, _, _ := runFile(t, "fail.jsonl", "-max-wall", "10s")
	if code != 1 {
		t.Errorf("exit code = %d, want 1: a FAIL event outranks -max-wall's 3", code)
	}
}

// TestReport_PassesUnknownLinesThrough covers a runner that writes something
// other than a go test event, such as go's own line on stdout: it reaches the
// log unchanged instead of being dropped.
func TestReport_PassesUnknownLinesThrough(t *testing.T) {
	t.Parallel()
	var out, errOut bytes.Buffer
	code := run(nil, strings.NewReader("go: downloading something\n\nnot json at all\n"),
		&out, &errOut, fixedHost())
	if code != 0 {
		t.Errorf("exit code = %d, want 0: no event failed", code)
	}
	want := "go: downloading something\nnot json at all\ntierwall: tier 0s bar 90s OK\ntierwall: host: at=end load1=unavailable loop=0ms\ntierwall: cpus: NumCPU=16 GOMAXPROCS=16 cgroup=unreadable\n"
	if out.String() != want {
		t.Errorf("stdout = %q, want %q", out.String(), want)
	}
}

// TestProbeLine pins -probe: it prints the host line at=start from the injected
// load and loop time and reads no stdin. Mutation: read the stream before the
// probe returns, or drop at=start, and the case goes red.
func TestProbeLine(t *testing.T) {
	t.Parallel()
	h := fixedHost()
	h.load1 = func() (float64, bool) { return 11.3, true }
	h.loop = func() time.Duration { return 42 * time.Millisecond }
	stdin := strings.NewReader("stream")
	var out, errOut bytes.Buffer
	code := run([]string{"-probe"}, stdin, &out, &errOut, h)
	if want := "tierwall: host: at=start load1=11.3 loop=42ms\n"; code != 0 || errOut.String() != "" || stdin.Len() != len("stream") || out.String() != want {
		t.Errorf("code = %d, stderr = %q, unread = %d, stdout = %q; want 0, no stderr, all input unread, %q", code, errOut.String(), stdin.Len(), out.String(), want)
	}
}

// TestHostLineAtEnd pins the report's host line at=end, load1=unavailable when
// the load cannot be read, and the exit code unchanged either way.
func TestHostLineAtEnd(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, file, line string
		ok               bool
		code             int
	}{
		{"readable load", "pass.jsonl", "tierwall: host: at=end load1=11.3 loop=42ms\n", true, 0},
		{"unreadable load", "pass.jsonl", "tierwall: host: at=end load1=unavailable loop=42ms\n", false, 0},
		{"unreadable load keeps a failed verdict", "fail.jsonl", "tierwall: host: at=end load1=unavailable loop=42ms\n", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := fixedHost()
			h.load1 = func() (float64, bool) { return 11.3, tc.ok }
			h.loop = func() time.Duration { return 42 * time.Millisecond }
			if code, out, errOut := runFileWith(t, tc.file, h); code != tc.code || errOut != "" || !strings.Contains(out, tc.line) {
				t.Errorf("code = %d, stderr = %q, stdout = %q; want code %d, no stderr, and %q", code, errOut, out, tc.code, tc.line)
			}
		})
	}
}

// TestReport_BadFlagIsARunnerFailure checks that a flag the report cannot read
// is exit 2, the code that means tierwall itself failed, and not 1, which
// means the tier's tests did. -h asks for the usage and is not a failure.
func TestReport_BadFlagIsARunnerFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want int
	}{
		{args: []string{"-nope"}, want: 2},
		{args: []string{"-h"}, want: 0},
	} {
		var out, errOut bytes.Buffer
		code := run(tc.args, strings.NewReader(""), &out, &errOut, fixedHost())
		if code != tc.want {
			t.Errorf("run(%v) exit code = %d, want %d", tc.args, code, tc.want)
		}
		if errOut.Len() == 0 {
			t.Errorf("run(%v) stderr is empty, want the usage there", tc.args)
		}
	}
}

// TestJSONLAppendsOneLinePerPackage pins the series -jsonl writes: one line
// per package the stream reported a verdict for, sorted by package, carrying
// the package's own wall and verdict, the run's id, the run's start, and the
// load it ran beside. A package that ran no tests is still a package the run
// covered, so it earns a line at its zero wall.
// Mutation: ignore -jsonl, and the file the case reads never exists.
func TestJSONLAppendsOneLinePerPackage(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "gate-walls.jsonl")
	h := fixedHost()
	h.load1 = func() (float64, bool) { return 11.3, true }

	code, _, stderr := runFileWith(t, "pass.jsonl", h, "-jsonl", path, "-run", "gate-1")
	if code != 0 {
		t.Errorf("exit code = %d, want 0: recording a series fails nothing", code)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want nothing", stderr)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the run wrote no series: %v", err)
	}
	want := strings.Join([]string{
		`{"ts":"2026-10-02T11:00:00-05:00","run":"gate-1","pkg":"github.com/steveyegge/gastown/internal/cmd","wall_s":203.4,"start_s":0,"result":"pass","load1":11.3}`,
		`{"ts":"2026-10-02T11:00:00-05:00","run":"gate-1","pkg":"github.com/steveyegge/gastown/internal/git","wall_s":22.7,"start_s":203.3,"result":"pass","load1":11.3}`,
		`{"ts":"2026-10-02T11:00:00-05:00","run":"gate-1","pkg":"github.com/steveyegge/gastown/internal/none","wall_s":0,"start_s":226.1,"result":"skip","load1":11.3}`,
		`{"ts":"2026-10-02T11:00:00-05:00","run":"gate-1","pkg":"github.com/steveyegge/gastown/internal/slot","wall_s":0.1,"start_s":245.4,"result":"pass","load1":11.3}`,
		`{"ts":"2026-10-02T11:00:00-05:00","run":"gate-1","pkg":"github.com/steveyegge/gastown/internal/tmux","wall_s":19,"start_s":226.3,"result":"pass","load1":11.3}`,
		"",
	}, "\n")
	if string(data) != want {
		t.Errorf("series = %q, want %q", string(data), want)
	}
}

// TestJSONLCachedPackageShipsNoWall pins how the series reads go test's result
// cache: a cached package keeps its line and its verdict, marked cached, and
// carries no wall_s, while a package that really ran keeps its wall_s and has
// no cached key. A reader takes wall_s only from lines without cached.
// Mutation: write the elapsed time for a cached package, and the cached line
// grows a wall_s key.
func TestJSONLCachedPackageShipsNoWall(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "gate-walls.jsonl")
	const stream = `{"Time":"2026-10-02T11:00:00.000000Z","Action":"start","Package":"example.com/cached"}
{"Time":"2026-10-02T11:00:00.100000Z","Action":"output","Package":"example.com/cached","Output":"ok  \texample.com/cached\t(cached)\n"}
{"Time":"2026-10-02T11:00:00.200000Z","Action":"pass","Package":"example.com/cached","Elapsed":0}
{"Time":"2026-10-02T11:00:00.300000Z","Action":"start","Package":"example.com/ran"}
{"Time":"2026-10-02T11:00:00.400000Z","Action":"output","Package":"example.com/ran","Output":"ok  \texample.com/ran\t1.500s\n"}
{"Time":"2026-10-02T11:00:00.500000Z","Action":"pass","Package":"example.com/ran","Elapsed":1.5}
`
	var out, errOut bytes.Buffer
	code := run([]string{"-jsonl", path, "-run", "gate-1"}, strings.NewReader(stream), &out, &errOut, fixedHost())
	if code != 0 {
		t.Fatalf("exit code = %d, want 0: stderr = %q", code, errOut.String())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the run wrote no series: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("series = %q, want two lines", data)
	}
	for i, tc := range []struct {
		pkg    string
		keys   []string
		absent []string
	}{
		{"example.com/cached", []string{"cached"}, []string{"wall_s"}},
		{"example.com/ran", []string{"wall_s"}, []string{"cached"}},
	} {
		var line map[string]json.RawMessage
		if err := json.Unmarshal([]byte(lines[i]), &line); err != nil {
			t.Fatalf("line %d is not JSON: %v", i, err)
		}
		if got := string(line["pkg"]); got != `"`+tc.pkg+`"` {
			t.Errorf("line %d pkg = %s, want %q", i, got, tc.pkg)
		}
		for _, k := range tc.keys {
			if _, ok := line[k]; !ok {
				t.Errorf("line %d (%s) has no %q key: %s", i, tc.pkg, k, lines[i])
			}
		}
		for _, k := range tc.absent {
			if _, ok := line[k]; ok {
				t.Errorf("line %d (%s) has a %q key: %s", i, tc.pkg, k, lines[i])
			}
		}
	}
}

// TestCachedMarkerIsTheThirdField pins which package lines mark a package cached:
// the "(cached)" third field, with or without a coverage figure after it. A
// measured line or a test's output holding the word marks nothing.
func TestCachedMarkerIsTheThirdField(t *testing.T) {
	t.Parallel()
	const pkg = `{"Action":"output","Package":"example.com/p","Output":"`
	const pass = `{"Action":"pass","Package":"example.com/p","Elapsed":0}`
	for _, tc := range []struct {
		name, stream string
		cached       bool
	}{
		{"marker alone", pkg + `ok  \texample.com/p\t(cached)\n"}` + "\n" + pass, true},
		{"marker with coverage", pkg + `ok  \texample.com/p\t(cached) coverage: 42.0% of statements\n"}` + "\n" + pass, true},
		{"measured with coverage", pkg + `ok  \texample.com/p\t1.5s coverage: 42.0% of statements\n"}` + "\n" + pass, false},
		{"marker in second field", pkg + `ok  \t(cached)\n"}` + "\n" + pass, false},
		{"test output holds the marker", `{"Action":"output","Package":"example.com/p","Test":"TestX","Output":"ok  \texample.com/p\t(cached)\n"}` + "\n" + pkg + `ok  \texample.com/p\t1.5s\n"}` + "\n" + pass, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "gate-walls.jsonl")
			var out, errOut bytes.Buffer
			if code := run([]string{"-jsonl", path, "-run", "gate-1"}, strings.NewReader(tc.stream), &out, &errOut, fixedHost()); code != 0 {
				t.Fatalf("exit code = %d, want 0: stderr = %q", code, errOut.String())
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("the run wrote no series: %v", err)
			}
			var line map[string]json.RawMessage
			if err := json.Unmarshal(data, &line); err != nil {
				t.Fatalf("series = %q, want one JSON line: %v", data, err)
			}
			if _, ok := line["cached"]; ok != tc.cached {
				t.Errorf("cached key present = %v, want %v: %s", ok, tc.cached, data)
			}
			if _, ok := line["wall_s"]; ok == tc.cached {
				t.Errorf("wall_s present = %v, want %v: %s", ok, !tc.cached, data)
			}
		})
	}
}

// TestJSONLEmptyStreamAppendsNothing checks that a stream with no package
// verdicts writes no file and says so on stderr: an empty run must not read as
// a run with nothing slow to report.
func TestJSONLEmptyStreamAppendsNothing(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "gate-walls.jsonl")
	var out, errOut bytes.Buffer
	code := run([]string{"-jsonl", path, "-run", "gate-1"},
		strings.NewReader("go: downloading something\n"), &out, &errOut, fixedHost())
	if code != 0 {
		t.Errorf("exit code = %d, want 0: an empty stream fails nothing", code)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat %s = %v, want no file: nothing was appended, so nothing was created", path, err)
	}
	if !strings.Contains(errOut.String(), "no package events") {
		t.Errorf("stderr = %q, want it to say nothing was appended", errOut.String())
	}
}

// TestJSONLUntimedStreamIsStampedFromTheClock covers a stream whose events
// carry no Time: the run is stamped from the clock rather than written with a
// zero time.
func TestJSONLUntimedStreamIsStampedFromTheClock(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "gate-walls.jsonl")
	const stream = `{"Action":"start","Package":"example.com/a"}
{"Action":"pass","Package":"example.com/a","Elapsed":1.5}
`
	var out, errOut bytes.Buffer
	code := run([]string{"-jsonl", path, "-run", "gate-1"}, strings.NewReader(stream), &out, &errOut, fixedHost())
	if code != 0 {
		t.Fatalf("exit code = %d, want 0: stderr = %q", code, errOut.String())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the run wrote no series: %v", err)
	}
	want := `{"ts":"2026-11-01T14:42:00Z","run":"gate-1","pkg":"example.com/a","wall_s":1.5,"result":"pass"}` + "\n"
	if string(data) != want {
		t.Errorf("series = %q, want %q", string(data), want)
	}
}

// TestTierwallStartOffsets pins start_s: the seconds from the stream's first
// event to the package's own first event, which shows in a gate log which
// packages waited on a build. Mutation: leave StartS nil and both lines lose it.
func TestTierwallStartOffsets(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "gate-walls.jsonl")
	const stream = `{"Time":"2026-10-02T11:00:00.000000Z","Action":"start","Package":"example.com/a"}
{"Time":"2026-10-02T11:00:01.000000Z","Action":"pass","Package":"example.com/a","Elapsed":1}
{"Time":"2026-10-02T11:00:20.000000Z","Action":"start","Package":"example.com/b"}
{"Time":"2026-10-02T11:00:22.500000Z","Action":"pass","Package":"example.com/b","Elapsed":2.5}
`
	var out, errOut bytes.Buffer
	if code := run([]string{"-jsonl", path, "-run", "gate-1"}, strings.NewReader(stream), &out, &errOut, fixedHost()); code != 0 {
		t.Fatalf("exit code = %d, want 0: stderr = %q", code, errOut.String())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the run wrote no series: %v", err)
	}
	want := `{"ts":"2026-10-02T11:00:00Z","run":"gate-1","pkg":"example.com/a","wall_s":1,"start_s":0,"result":"pass"}
{"ts":"2026-10-02T11:00:00Z","run":"gate-1","pkg":"example.com/b","wall_s":2.5,"start_s":20,"result":"pass"}
`
	if string(data) != want {
		t.Errorf("series = %q, want %q", string(data), want)
	}
}

// TestTierSpansJoinedStreams pins the tier and start_s when two go test -json
// streams are joined end to end and the second began and ended before the
// first: the tier runs from the earliest event to the latest, and no package
// starts before the earliest event. Mutation: take the first and last event
// read, and the tier and the second stream's start_s go negative.
func TestTierSpansJoinedStreams(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "gate-walls.jsonl")
	const stream = `{"Time":"2026-10-02T11:00:20.000000Z","Action":"start","Package":"example.com/a"}
{"Time":"2026-10-02T11:00:30.000000Z","Action":"pass","Package":"example.com/a","Elapsed":10}
{"Time":"2026-10-02T11:00:00.000000Z","Action":"start","Package":"example.com/b"}
{"Time":"2026-10-02T11:00:10.000000Z","Action":"pass","Package":"example.com/b","Elapsed":10}
`
	var out, errOut bytes.Buffer
	if code := run([]string{"-jsonl", path, "-run", "gate-1"}, strings.NewReader(stream), &out, &errOut, fixedHost()); code != 0 {
		t.Fatalf("exit code = %d, want 0: stderr = %q", code, errOut.String())
	}
	if !strings.Contains(out.String(), "tierwall: tier 30s bar 90s OK\n") {
		t.Errorf("stdout = %q, want a 30s tier from 11:00:00 to 11:00:30", out.String())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the run wrote no series: %v", err)
	}
	want := `{"ts":"2026-10-02T11:00:00Z","run":"gate-1","pkg":"example.com/a","wall_s":10,"start_s":20,"result":"pass"}
{"ts":"2026-10-02T11:00:00Z","run":"gate-1","pkg":"example.com/b","wall_s":10,"start_s":0,"result":"pass"}
`
	if string(data) != want {
		t.Errorf("series = %q, want %q", string(data), want)
	}
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		var w struct {
			StartS *float64 `json:"start_s"`
		}
		if err := json.Unmarshal([]byte(line), &w); err != nil {
			t.Fatalf("series line %q: %v", line, err)
		}
		if w.StartS == nil || *w.StartS < 0 {
			t.Errorf("start_s = %v, want zero or more", w.StartS)
		}
	}
}

// TestTierwallStartAbsentWithoutTime pins a package whose own events carry no
// time: its series line grows no start_s and keeps every field it had, even
// when another package gives the stream a first event to measure from.
// Mutation: fall back to the run's first event, and the line gains start_s.
func TestTierwallStartAbsentWithoutTime(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "gate-walls.jsonl")
	const stream = `{"Action":"start","Package":"example.com/a"}
{"Action":"pass","Package":"example.com/a","Elapsed":1.5}
{"Time":"2026-10-02T11:00:00.000000Z","Action":"start","Package":"example.com/b"}
{"Time":"2026-10-02T11:00:02.000000Z","Action":"pass","Package":"example.com/b","Elapsed":2}
`
	var out, errOut bytes.Buffer
	if code := run([]string{"-jsonl", path, "-run", "gate-1"}, strings.NewReader(stream), &out, &errOut, fixedHost()); code != 0 {
		t.Fatalf("exit code = %d, want 0: stderr = %q", code, errOut.String())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the run wrote no series: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("series = %q, want two lines", data)
	}
	want := `{"ts":"2026-10-02T11:00:00Z","run":"gate-1","pkg":"example.com/a","wall_s":1.5,"result":"pass"}`
	if lines[0] != want {
		t.Errorf("untimed package line = %q, want %q", lines[0], want)
	}
}

// TestJSONLNeedsARun checks that -jsonl without -run is the runner's own
// failure and writes nothing: a series line with no run cannot be placed.
func TestJSONLNeedsARun(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "gate-walls.jsonl")
	var out, errOut bytes.Buffer
	code := run([]string{"-jsonl", path}, strings.NewReader(""), &out, &errOut, fixedHost())
	if code != 2 {
		t.Errorf("exit code = %d, want 2: the flag set is the runner's failure", code)
	}
	if !strings.Contains(errOut.String(), "-run") {
		t.Errorf("stderr = %q, want it to name the missing -run", errOut.String())
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat %s = %v, want no file: a refused run writes no series", path, err)
	}
}

// TestJSONLSeriesFailuresLeaveTheVerdictAlone pins the contract the gate is
// wired on: every way the series can fail is reported on stderr naming the
// file and by exit code 4, which the gate reads as its "series incomplete"
// alarm. The report still prints, and a failed package (1) or an over-wall tier
// (3) keeps its own code, because wall time never fails a run.
func TestJSONLSeriesFailuresLeaveTheVerdictAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(h *host)
	}{
		{"the directory cannot be made", func(h *host) {
			h.mkdir = func(string) error { return errors.New("read-only file system") }
		}},
		{"the file cannot be opened", func(h *host) {
			h.open = func(string) (io.WriteCloser, error) { return nil, errors.New("no such device") }
		}},
		{"the write is rejected", func(h *host) {
			h.open = func(string) (io.WriteCloser, error) {
				return failingFile{writeErr: errors.New("disk full")}, nil
			}
		}},
		{"the close is rejected", func(h *host) {
			h.open = func(string) (io.WriteCloser, error) {
				return failingFile{closeErr: errors.New("stale NFS handle")}, nil
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "gate-walls.jsonl")
			h := fixedHost()
			tc.setup(&h)

			code, stdout, stderr := runFileWith(t, "pass.jsonl", h, "-jsonl", path, "-run", "gate-1")
			if code != 4 {
				t.Errorf("exit code = %d, want 4: a series that could not be written is the gate's alarm", code)
			}
			if !strings.Contains(stderr, path) {
				t.Errorf("stderr = %q, want it to name %s", stderr, path)
			}
			if !strings.Contains(stdout, "tierwall: tier ") {
				t.Errorf("stdout = %q, want the report still printed", stdout)
			}
		})
	}
}

// failingFile is a series file whose write or close fails: the failures a real
// file on a healthy host cannot be made to reach.
type failingFile struct {
	writeErr error
	closeErr error
}

func (f failingFile) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return len(p), nil
}

func (f failingFile) Close() error { return f.closeErr }

// TestJSONLSeriesRelativePathIsTakenFromTheTown pins the wiring's one
// assumption: the Makefile names the series with a relative path, and the tool
// places it under the town it found, creating the runtime directory.
func TestJSONLSeriesRelativePathIsTakenFromTheTown(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	h := fixedHost()
	h.town = func() string { return town }
	h.mkdir = func(dir string) error { return os.MkdirAll(dir, 0o755) }

	code, _, stderr := runFileWith(t, "pass.jsonl", h, "-jsonl", ".runtime/metrics/gate-walls.jsonl", "-run", "gate-1")
	if code != 0 {
		t.Fatalf("exit code = %d, want 0: stderr = %q", code, stderr)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want nothing", stderr)
	}
	data, err := os.ReadFile(filepath.Join(town, ".runtime", "metrics", "gate-walls.jsonl"))
	if err != nil {
		t.Fatalf("the run wrote no series under the town: %v", err)
	}
	if got := strings.Count(string(data), "\n"); got != 5 {
		t.Errorf("series has %d lines, want one per package (5): %q", got, data)
	}
}

// TestJSONLSeriesRelativePathWithoutATownPrintsToTheLog pins what a CI gate,
// whose checkout sits in no town, reads from its job log: the lines its series
// file would have carried, printed under tierwall-series: with a notice, and a
// passing run still exits 0. Mutation: return the old "no town root" error and
// the run exits 4 with no series line.
func TestJSONLSeriesRelativePathWithoutATownPrintsToTheLog(t *testing.T) {
	t.Parallel()
	const path = ".runtime/metrics/gate-walls.jsonl"
	h := fixedHost()
	h.env = func(key string) string {
		if key == "GITHUB_ACTIONS" {
			return "true"
		}
		return ""
	}
	code, stdout, stderr := runFileWith(t, "pass.jsonl", h, "-jsonl", path, "-run", "gate-1")
	if code != 0 {
		t.Fatalf("exit code = %d, want 0: a series printed to the log fails nothing; stderr = %q", code, stderr)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want nothing", stderr)
	}
	if !strings.HasPrefix(stdout, "tierwall: github.com/steveyegge/gastown/internal/cmd 203.4s\n") {
		t.Errorf("stdout = %q, want the report's package lines first", stdout)
	}
	var pkgs []string
	for _, line := range strings.Split(stdout, "\n") {
		if !strings.HasPrefix(line, seriesLogPrefix) {
			continue
		}
		var got struct {
			Pkg   string   `json:"pkg"`
			WallS *float64 `json:"wall_s"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, seriesLogPrefix)), &got); err != nil {
			t.Fatalf("series line %q is not JSON: %v", line, err)
		}
		if got.WallS == nil {
			t.Errorf("series line for %s carries no wall_s: %s", got.Pkg, line)
		}
		pkgs = append(pkgs, got.Pkg)
	}
	want := strings.Join([]string{
		"github.com/steveyegge/gastown/internal/cmd",
		"github.com/steveyegge/gastown/internal/git",
		"github.com/steveyegge/gastown/internal/none",
		"github.com/steveyegge/gastown/internal/slot",
		"github.com/steveyegge/gastown/internal/tmux",
	}, ",")
	if got := strings.Join(pkgs, ","); got != want {
		t.Errorf("series packages = %v, want every package the stream reported: %s", pkgs, want)
	}
	notice := "tierwall: no town root was found, so the wall series above went into this log instead of " + path
	if !strings.Contains(stdout, notice+"\n") {
		t.Errorf("stdout = %q, want the notice %q", stdout, notice)
	}
	if cpus := "tierwall: cpus: NumCPU=16 GOMAXPROCS=16 cgroup=unreadable\n"; !strings.HasSuffix(stdout, cpus) {
		t.Errorf("stdout = %q, want it to end with the cpus line", stdout)
	}
}

// TestJSONLSeriesRelativePathWithoutATownOutsideCINeedsATown pins the town
// gate's alarm: a CI run is GITHUB_ACTIONS=true and nothing else, so a run with
// the variable unset or false and no town root still exits 4 and prints no
// series lines. Mutation: drop the CI check in appendSeries and every row
// exits 0.
func TestJSONLSeriesRelativePathWithoutATownOutsideCINeedsATown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ci   string
	}{
		{"unset", ""},
		{"false", "false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const path = ".runtime/metrics/gate-walls.jsonl"
			h := fixedHost()
			h.env = func(string) string { return tc.ci }
			code, stdout, stderr := runFileWith(t, "pass.jsonl", h, "-jsonl", path, "-run", "gate-1")
			if code != 4 {
				t.Errorf("exit code = %d, want 4: a no-town run outside CI is the gate's alarm", code)
			}
			if !strings.Contains(stderr, path) {
				t.Errorf("stderr = %q, want it to name the path it could not place", stderr)
			}
			if !strings.Contains(stderr, "no town root") {
				t.Errorf("stderr = %q, want it to say why nothing was appended", stderr)
			}
			if strings.Contains(stdout, seriesLogPrefix) {
				t.Errorf("stdout = %q, want no series line outside CI", stdout)
			}
			if !strings.Contains(stdout, "tierwall: tier ") {
				t.Errorf("stdout = %q, want the report still printed", stdout)
			}
		})
	}
}

// TestJSONLSeriesTownPathThatCannotBeWrittenKeepsTheAlarm pins the town gate's
// alarm: with a town root found, a series its file cannot take still exits 4
// and names the path, and nothing is printed into the log, even in CI.
// Mutation: treat a town path's write failure as the log fallback and the run
// exits 0.
func TestJSONLSeriesTownPathThatCannotBeWrittenKeepsTheAlarm(t *testing.T) {
	t.Parallel()
	const path = ".runtime/metrics/gate-walls.jsonl"
	h := fixedHost()
	h.town = func() string { return t.TempDir() }
	h.mkdir = func(string) error { return errors.New("read-only file system") }
	h.env = func(string) string { return "true" }
	code, stdout, stderr := runFileWith(t, "pass.jsonl", h, "-jsonl", path, "-run", "gate-1")
	if code != 4 {
		t.Errorf("exit code = %d, want 4: a town's series it cannot write is the gate's alarm", code)
	}
	if !strings.Contains(stderr, path) {
		t.Errorf("stderr = %q, want it to name %s", stderr, path)
	}
	if strings.Contains(stdout, seriesLogPrefix) {
		t.Errorf("stdout = %q, want no series printed to the log: the town's file is where it goes", stdout)
	}
}

// TestJSONLSeriesRelativePathNoEventsPrintsNothing pins the empty stream ahead
// of the town lookup, on the CI path where the log fallback would otherwise
// fire: a run with no package events has nothing to print to the log either,
// and says so on stderr. Mutation: look for the town before checking for
// events and the notice is printed with an empty series line under it.
func TestJSONLSeriesRelativePathNoEventsPrintsNothing(t *testing.T) {
	t.Parallel()
	h := fixedHost()
	h.env = func(string) string { return "true" }
	var out, errOut bytes.Buffer
	code := run([]string{"-jsonl", ".runtime/metrics/gate-walls.jsonl", "-run", "gate-1"},
		strings.NewReader("go: downloading something\n"), &out, &errOut, h)
	if code != 0 {
		t.Errorf("exit code = %d, want 0: an empty stream fails nothing", code)
	}
	if strings.Contains(out.String(), seriesLogPrefix) {
		t.Errorf("stdout = %q, want no series line: there was nothing to print", out.String())
	}
	if !strings.Contains(errOut.String(), "no package events") {
		t.Errorf("stderr = %q, want it to say nothing was appended", errOut.String())
	}
}

// TestJSONLSeriesLogLeavesTheVerdictAlone pins the log fallback against a red
// stream: a failed package still exits 1 with its series printed to the log.
func TestJSONLSeriesLogLeavesTheVerdictAlone(t *testing.T) {
	t.Parallel()
	h := fixedHost()
	h.env = func(string) string { return "true" }
	code, stdout, _ := runFileWith(t, "fail.jsonl", h,
		"-jsonl", ".runtime/metrics/gate-walls.jsonl", "-run", "gate-1")
	if code != 1 {
		t.Errorf("exit code = %d, want 1: the report's own verdict stands", code)
	}
	if !strings.Contains(stdout, seriesLogPrefix) {
		t.Errorf("stdout = %q, want the series printed to the log", stdout)
	}
}

// TestTownRootAtReadsTheOutermostTown checks the two places townRoot looks:
// the working directory, for a gate run inside the town, and the repository's
// shared git dir, for a landing's throwaway worktree outside it. A rig carries
// a mayor/ of its own, so only the outermost mayor/town.json is the town.
func TestTownRootAtReadsTheOutermostTown(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := os.MkdirAll(filepath.Join(town, "mayor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(town, "mayor", "town.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rig := filepath.Join(town, "gastown", "mayor", "rig")
	if err := os.MkdirAll(rig, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	noRepo := func() (string, error) { return "", errors.New("not a repository") }

	for _, tc := range []struct {
		name   string
		getwd  func() (string, error)
		common func() (string, error)
		want   string
	}{
		{"the working directory is in the town", func() (string, error) { return rig, nil }, noRepo, town},
		{"the repository is in the town", func() (string, error) { return outside, nil }, func() (string, error) { return filepath.Join(rig, ".git"), nil }, town},
		{"neither is in a town", func() (string, error) { return outside, nil }, noRepo, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := townRootAt(tc.getwd, tc.common); got != tc.want {
				t.Errorf("townRootAt = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestOpenAppendAppendsAcrossOpens pins the series file's open mode: every run
// appends to the wall series, so two opens of one path leave the second run's
// lines after the first run's. Every other case opens the file once, so a
// truncating open costs nothing there. Mutation: os.O_APPEND to os.O_TRUNC, and
// the second open erases the first run's line.
func TestOpenAppendAppendsAcrossOpens(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "gate-walls.jsonl")
	for _, line := range []string{"first run\n", "second run\n"} {
		f, err := openAppend(path)
		if err != nil {
			t.Fatalf("openAppend(%s) = %v", path, err)
		}
		if _, err := io.WriteString(f, line); err != nil {
			t.Fatalf("write %q: %v", line, err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("close after %q: %v", line, err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the two opens wrote no file: %v", err)
	}
	if want := "first run\nsecond run\n"; string(data) != want {
		t.Errorf("file = %q, want %q: each run appends, never truncates the series", data, want)
	}
}

// TestAppendSeries_UnencodableLineIsAnError checks that a line the encoder
// cannot render is refused by the appending call site, not written without its
// time and not reported as a series it recorded.
func TestAppendSeries_UnencodableLineIsAnError(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "gate-walls.jsonl")
	r := newReport(io.Discard)
	r.results["example.com/a"] = "pass"
	r.first = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)

	if _, err := appendSeries(path, "gate-1", r, fixedHost(), io.Discard); err == nil {
		t.Fatal("appendSeries returned no error for a timestamp json cannot encode")
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat %s = %v, want no file: a refused series writes nothing", path, err)
	}
}

// TestGitCommonDirFromReadsTheCommand checks the one git call the town lookup
// makes: its output names the common dir, and a command that fails is an error
// the caller sees rather than an empty path read as "no repository".
func TestGitCommonDirFromReadsTheCommand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		run     func() ([]byte, error)
		want    string
		wantErr bool
	}{
		{"the command answers", func() ([]byte, error) { return []byte(" /town/rig/.git\n"), nil }, "/town/rig/.git", false},
		{"the command fails", func() ([]byte, error) { return nil, errors.New("exit status 128") }, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := gitCommonDirFrom(tc.run)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, want error: %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("common dir = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestTierwallReportAndExitCodeUnchanged checks that -jsonl and -run add a
// series and change nothing the report prints or the code it exits.
func TestTierwallReportAndExitCodeUnchanged(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "gate-walls.jsonl")
	plainCode, plainOut, plainErr := runFile(t, "pass.jsonl")
	seriesCode, seriesOut, seriesErr := runFile(t, "pass.jsonl", "-jsonl", path, "-run", "gate-1")
	if seriesCode != plainCode {
		t.Errorf("exit code with -jsonl = %d, want %d", seriesCode, plainCode)
	}
	if seriesOut != plainOut {
		t.Errorf("stdout with -jsonl = %q, want the report unchanged: %q", seriesOut, plainOut)
	}
	if seriesErr != plainErr {
		t.Errorf("stderr with -jsonl = %q, want %q", seriesErr, plainErr)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the flags wrote no series: %v", err)
	}
}

// TestSecs_RendersTenthsOfASecond pins the report's one number format, which
// both the package lines and the tier line are read at.
func TestSecs_RendersTenthsOfASecond(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"90s", "90s"},
		{"203.4s", "203.4s"},
		{"0.784s", "0.8s"},
		{"0.017s", "0s"},
		{"0s", "0s"},
		{"0.95s", "1s"},
	} {
		d, err := time.ParseDuration(tc.in)
		if err != nil {
			t.Fatal(err)
		}
		if got := secs(d); got != tc.want {
			t.Errorf("secs(%s) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// actionGraphLines returns the lines of a report that -actiongraph wrote.
func actionGraphLines(report string) []string {
	var lines []string
	for _, line := range strings.Split(report, "\n") {
		if strings.HasPrefix(line, "tierwall: actiongraph: ") {
			lines = append(lines, line)
		}
	}
	return lines
}

// -actiongraph lists the five longest build, link and vet actions of the go
// command's graph, longest first. A cache check and an action that never ran
// are not listed, and start and end count from the earliest start in the graph.
func TestActionGraph_PrintsTheFiveLongestLongestFirst(t *testing.T) {
	t.Parallel()
	const path = "testdata/actiongraph.json"
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	h := fixedHost()
	h.readFile = func(name string) ([]byte, error) {
		if name == path {
			return data, nil
		}
		return nil, fs.ErrNotExist
	}
	var out, errOut bytes.Buffer
	code := run([]string{"-actiongraph", path}, strings.NewReader(""), &out, &errOut, h)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	want := strings.Join([]string{
		"tierwall: actiongraph: build internal/cmd start=1s end=9s took=8s",
		"tierwall: actiongraph: vet internal/y start=0.5s end=6.5s took=6s",
		"tierwall: actiongraph: link cmd/gt start=9s end=14s took=5s",
		"tierwall: actiongraph: build internal/x start=0s end=3s took=3s",
		"tierwall: actiongraph: vet internal/daemon start=2s end=4.5s took=2.5s",
	}, "\n")
	if got := strings.Join(actionGraphLines(out.String()), "\n"); got != want {
		t.Errorf("actiongraph lines:\n%s\nwant:\n%s", got, want)
	}
}

// A graph that is missing, unreadable or malformed prints one line saying so
// and changes nothing else: the exit code is go test's verdict, 1 for a failing
// stream and 0 otherwise.
func TestActionGraph_BadGraphPrintsOneLineAndKeepsTheExitCode(t *testing.T) {
	t.Parallel()
	const path = "gate.actiongraph.json"
	const failing = `{"Action":"fail","Package":"example.com/p","Elapsed":0.1}` + "\n"
	missing := &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
	for _, tc := range []struct {
		name    string
		readErr error
		data    []byte
		stream  string
		code    int
		what    string
	}{
		{"missing", missing, nil, "", 0, "missing"},
		{"unreadable", errors.New("permission denied"), nil, "", 0, "unreadable"},
		{"truncated", nil, []byte("[{"), "", 0, "malformed"},
		{"object", nil, []byte(`{"Mode":"build"}`), "", 0, "malformed"},
		{"null", nil, []byte("null"), "", 0, "malformed"},
		{"missing under a failing stream", missing, nil, failing, 1, "missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := fixedHost()
			h.readFile = func(name string) ([]byte, error) {
				if name != path {
					return nil, fs.ErrNotExist
				}
				return tc.data, tc.readErr
			}
			var out, errOut bytes.Buffer
			code := run([]string{"-actiongraph", path}, strings.NewReader(tc.stream), &out, &errOut, h)
			if code != tc.code {
				t.Errorf("exit code = %d, want %d", code, tc.code)
			}
			want := "tierwall: actiongraph: " + path + " is " + tc.what
			if got := actionGraphLines(out.String()); len(got) != 1 || got[0] != want {
				t.Errorf("actiongraph lines = %q, want [%q]", got, want)
			}
		})
	}
}

// A graph that parsed but holds no timed build, link or vet action prints one
// line naming the file, so it is not read as a healthy run.
func TestActionGraph_NoTimedActionsPrintsOneLine(t *testing.T) {
	t.Parallel()
	const path = "gate.actiongraph.json"
	const want = "tierwall: actiongraph: " + path + " has no timed build, link or vet actions"
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"empty", []byte("[]")},
		{"cache hits only", []byte(`[{"Mode":"build","Package":"example.com/p","TimeStart":"0001-01-01T00:00:00Z","TimeDone":"0001-01-01T00:00:00Z"}]`)},
		{"no build mode", []byte(`[{"Mode":"test","Package":"example.com/p","TimeStart":"2026-12-24T10:00:00Z","TimeDone":"2026-12-24T10:00:01Z"}]`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := fixedHost()
			h.readFile = func(name string) ([]byte, error) {
				if name != path {
					return nil, fs.ErrNotExist
				}
				return tc.data, nil
			}
			var out, errOut bytes.Buffer
			code := run([]string{"-actiongraph", path}, strings.NewReader(""), &out, &errOut, h)
			if code != 0 {
				t.Errorf("exit code = %d, want 0", code)
			}
			if got := actionGraphLines(out.String()); len(got) != 1 || got[0] != want {
				t.Errorf("actiongraph lines = %q, want [%q]", got, want)
			}
		})
	}
}

// slowPackageLines runs -actiongraph over a stream and a graph and returns the
// per-package lines, which start with the package path, not a mode.
func slowPackageLines(t *testing.T, stream, graph string) []string {
	t.Helper()
	h := fixedHost()
	h.readFile = func(string) ([]byte, error) { return []byte(graph), nil }
	var out, errOut bytes.Buffer
	if code := run([]string{"-actiongraph", "g.json"}, strings.NewReader(stream), &out, &errOut, h); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	var lines []string
	for _, line := range actionGraphLines(out.String()) {
		if strings.HasPrefix(line, "tierwall: actiongraph: example.com/") {
			lines = append(lines, line)
		}
	}
	return lines
}

// -actiongraph names the build, link and vet actions of a package whose test
// wall is over 10s, with the link's ready time, and prints no line for a shorter
// package. The link is the test binary p.test, which go test reports under p; a
// later build of that test main is skipped, so build is p's own compile.
func TestActionGraph_NamesTheActionsOfAPackageOverTenSeconds(t *testing.T) {
	t.Parallel()
	const stream = `{"Action":"pass","Package":"example.com/slow","Elapsed":12}
{"Action":"pass","Package":"example.com/quick","Elapsed":4}
`
	const graph = `[
{"Mode":"vet","Package":"example.com/slow","TimeStart":"2026-12-24T10:00:00Z","TimeDone":"2026-12-24T10:00:06Z"},
{"Mode":"build","Package":"example.com/slow","TimeStart":"2026-12-24T10:00:01Z","TimeDone":"2026-12-24T10:00:09Z"},
{"Mode":"build","Package":"example.com/slow.test","TimeStart":"2026-12-24T10:00:09Z","TimeDone":"2026-12-24T10:00:10Z"},
{"Mode":"link","Package":"example.com/slow.test","TimeReady":"2026-12-24T10:00:09Z","TimeStart":"2026-12-24T10:00:10Z","TimeDone":"2026-12-24T10:00:14Z"},
{"Mode":"build","Package":"example.com/quick","TimeStart":"2026-12-24T10:00:00Z","TimeDone":"2026-12-24T10:00:03Z"},
{"Mode":"link","Package":"example.com/quick.test","TimeReady":"2026-12-24T10:00:03Z","TimeStart":"2026-12-24T10:00:03Z","TimeDone":"2026-12-24T10:00:05Z"}
]`
	const want = "tierwall: actiongraph: example.com/slow build start=1s end=9s link ready=9s start=10s end=14s vet start=0s end=6s"
	if got := strings.Join(slowPackageLines(t, stream, graph), "\n"); got != want {
		t.Errorf("package lines:\n%s\nwant:\n%s", got, want)
	}
}

// A build of the external test package example.com/slow_test finishes after p
// and is not p's own compile, so build stays p's compile and does not move to
// start=8s end=9s. Without the _test skip in printPackageActions that later
// build would take the build slot.
func TestActionGraph_ExternalTestPackageBuildIsNotPackageBuild(t *testing.T) {
	t.Parallel()
	const stream = `{"Action":"pass","Package":"example.com/slow","Elapsed":12}` + "\n"
	const graph = `[
{"Mode":"build","Package":"example.com/slow","TimeStart":"2026-12-24T10:00:01Z","TimeDone":"2026-12-24T10:00:09Z"},
{"Mode":"build","Package":"example.com/slow_test","TimeStart":"2026-12-24T10:00:09Z","TimeDone":"2026-12-24T10:00:10Z"},
{"Mode":"link","Package":"example.com/slow.test","TimeReady":"2026-12-24T10:00:09Z","TimeStart":"2026-12-24T10:00:10Z","TimeDone":"2026-12-24T10:00:14Z"}
]`
	const want = "tierwall: actiongraph: example.com/slow build start=0s end=8s link ready=8s start=9s end=13s"
	if got := strings.Join(slowPackageLines(t, stream, graph), "\n"); got != want {
		t.Errorf("package lines:\n%s\nwant:\n%s", got, want)
	}
}

// A package over 10s whose graph holds no vet action prints its line without a
// vet segment, and a link with no ready time prints no ready.
func TestActionGraph_PackageWithNoVetPrintsItsLineWithoutOne(t *testing.T) {
	t.Parallel()
	const stream = `{"Action":"pass","Package":"example.com/slow","Elapsed":12}` + "\n"
	const graph = `[
{"Mode":"build","Package":"example.com/slow","TimeStart":"2026-12-24T10:00:00Z","TimeDone":"2026-12-24T10:00:08Z"},
{"Mode":"link","Package":"example.com/slow.test","TimeStart":"2026-12-24T10:00:08Z","TimeDone":"2026-12-24T10:00:11Z"}
]`
	const want = "tierwall: actiongraph: example.com/slow build start=0s end=8s link start=8s end=11s"
	if got := strings.Join(slowPackageLines(t, stream, graph), "\n"); got != want {
		t.Errorf("package lines:\n%s\nwant:\n%s", got, want)
	}
}

// A series failure never hides a verdict: a failed package still exits 1, and
// an over-wall tier still exits 3, with the series unwritable as well.
func TestJSONLSeriesFailureDoesNotMaskTheVerdict(t *testing.T) {
	t.Parallel()
	h := fixedHost()
	h.mkdir = func(string) error { return errors.New("read-only file system") }
	path := filepath.Join(t.TempDir(), "gate-walls.jsonl")
	if code, _, _ := runFileWith(t, "fail.jsonl", h, "-jsonl", path, "-run", "gate-1"); code != 1 {
		t.Errorf("failed package with an unwritable series: exit code = %d, want 1", code)
	}
}

// TestSlowTestsListedFromTheStream pins -slow-tests on a fixed stream with a
// test of 1s, one of 5s, one of 31s and a subtest of 30s: the 5s and 31s tests
// print under the package that ran them, slowest first. The 1s test and the
// subtest, whose time sits inside its parent's, print nothing. Mutation: raise
// tiersweep.SlowTest above 5s and the 5s line goes; drop the threshold and the
// 1s line appears.
func TestSlowTestsListedFromTheStream(t *testing.T) {
	t.Parallel()
	code, stdout, stderr := runFile(t, "slow.jsonl", "-slow-tests")
	if code != 0 {
		t.Errorf("exit code = %d, want 0: a passing stream is go test's verdict", code)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want nothing", stderr)
	}
	want := strings.Join([]string{
		"tierwall: github.com/steveyegge/gastown/internal/daemon 37s",
		"tierwall: slow tests",
		"tierwall:   github.com/steveyegge/gastown/internal/daemon TestLong 31s",
		"tierwall:   github.com/steveyegge/gastown/internal/daemon TestFive 5s",
		"tierwall: phases github.com/steveyegge/gastown/internal/daemon serial 37s parallel 0s",
		"tierwall: tier 37s bar 90s OK",
		"tierwall: host: at=end load1=unavailable loop=0ms",
		"tierwall: cpus: NumCPU=16 GOMAXPROCS=16 cgroup=unreadable",
		"",
	}, "\n")
	if stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
}

// TestSlowTestsHeaderPrintsWithNoSlowTest pins the header's contract: a
// -slow-tests run that found nothing of 5s or more still prints
// `tierwall: slow tests`, so the gate log reads as a check that ran and found
// nothing, not as a flag left off. Mutation: print the header only for a
// non-empty list, and the line goes.
func TestSlowTestsHeaderPrintsWithNoSlowTest(t *testing.T) {
	t.Parallel()
	stream := strings.Join([]string{
		`{"Action":"pass","Package":"example.com/fx/a","Test":"TestQuick","Elapsed":1}`,
		`{"Action":"pass","Package":"example.com/fx/a","Elapsed":2}`,
		"",
	}, "\n")
	var out, errOut bytes.Buffer
	if code := run([]string{"-slow-tests"}, strings.NewReader(stream), &out, &errOut, fixedHost()); code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr %q", code, errOut.String())
	}
	lines := strings.Split(out.String(), "\n")
	header := -1
	for i, line := range lines {
		if line == "tierwall: slow tests" {
			header = i
		}
	}
	if header < 0 {
		t.Fatalf("stdout = %q, want the slow-test header even with no slow test", out.String())
	}
	if next := lines[header+1]; strings.HasPrefix(next, "tierwall:   ") {
		t.Errorf("stdout = %q, want no test line under the header, got %q", out.String(), next)
	}
}

// TestSlowTestsOffByDefault pins the flag's default: without -slow-tests the
// pass and fail fixtures print no slow-test header and no test line. Their
// exact reports are pinned byte for byte by the two TestReport cases above.
// Mutation: default the flag on, and the header appears in both reports.
func TestSlowTestsOffByDefault(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"pass.jsonl", "fail.jsonl"} {
		_, stdout, _ := runFile(t, name)
		if strings.Contains(stdout, "tierwall: slow tests") {
			t.Errorf("%s without -slow-tests printed the slow-test header: %q", name, stdout)
		}
		for _, line := range strings.Split(stdout, "\n") {
			if strings.HasPrefix(line, "tierwall:   ") {
				t.Errorf("%s without -slow-tests printed a test line %q", name, line)
			}
		}
	}
}

// TestSlowTestsSeriesTagsTheTests pins what -jsonl appends with -slow-tests:
// the package's line, then one timings line per slow test in the sweep's
// format, kind "test", tier "unit", elapsed_ms, slowest first. Mutation: stop
// appending the test lines, and the file ends after the package line.
func TestSlowTestsSeriesTagsTheTests(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "gate-walls.jsonl")
	code, _, stderr := runFileWith(t, "slow.jsonl", fixedHost(), "-slow-tests", "-jsonl", path, "-run", "gate-1")
	if code != 0 {
		t.Errorf("exit code = %d, want 0: recording a series fails nothing", code)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want nothing", stderr)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the run wrote no series: %v", err)
	}
	want := strings.Join([]string{
		`{"ts":"2026-10-02T11:00:00-05:00","run":"gate-1","pkg":"github.com/steveyegge/gastown/internal/daemon","wall_s":37,"start_s":0,"result":"pass"}`,
		`{"kind":"test","tier":"unit","package":"github.com/steveyegge/gastown/internal/daemon","test":"TestLong","elapsed_ms":31000}`,
		`{"kind":"test","tier":"unit","package":"github.com/steveyegge/gastown/internal/daemon","test":"TestFive","elapsed_ms":5000}`,
		"",
	}, "\n")
	if string(data) != want {
		t.Errorf("series = %q, want %q", string(data), want)
	}
}

// TestSlowTestsMalformedEventKeepsTheWalls pins the refusal: a JSON object line
// that is not a go test event exits 2 and names the line number on stderr, and
// the package walls and the tier line still print, so one bad line does not
// drop every wall. No slow-test list prints, so no list is short of tests, and
// no event text reaches stderr. Mutation: return before the report on a parse
// error, and stdout loses the wall lines.
func TestSlowTestsMalformedEventKeepsTheWalls(t *testing.T) {
	t.Parallel()
	stream := `{"Action":"pass","Package":"example.com/fx/a","Test":"TestA","Elapsed":6}` + "\n" +
		`{"Action":"pass","Package":"example.com/fx/a","Elapsed":7}` + "\n" +
		`{"Action":5,"Package":"example.com/fx/a","Output":"secret-ish text"}` + "\n"
	var out, errOut bytes.Buffer
	code := run([]string{"-slow-tests"}, strings.NewReader(stream), &out, &errOut, fixedHost())
	if code != 2 {
		t.Errorf("exit code = %d, want 2: a malformed event is the runner's failure", code)
	}
	for _, want := range []string{"tierwall: example.com/fx/a 7s\n", "tierwall: tier 0s bar 90s OK\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("stdout = %q, want it to hold %q", out.String(), want)
		}
	}
	if strings.Contains(out.String(), "tierwall: slow tests") {
		t.Errorf("stdout = %q, want no slow-test list after a malformed event", out.String())
	}
	if want := "tierwall: slow tests: line 3: malformed go test -json event\n"; errOut.String() != want {
		t.Errorf("stderr = %q, want %q", errOut.String(), want)
	}
}

// TestJSONLUsageNamesTheSlowTestLines pins the -jsonl usage: with -slow-tests
// the series also takes one timings line per slow test, so the help must not
// say it takes one line per package only. Mutation: restore the old wording.
func TestJSONLUsageNamesTheSlowTestLines(t *testing.T) {
	t.Parallel()
	var out, errOut bytes.Buffer
	if code := run([]string{"-h"}, strings.NewReader(""), &out, &errOut, fixedHost()); code != 0 {
		t.Fatalf("exit code = %d, want 0 for -h", code)
	}
	if want := "one per slow test with -slow-tests"; !strings.Contains(errOut.String(), want) {
		t.Errorf("usage = %q, want it to say %q", errOut.String(), want)
	}
}

// TestSlowTestsMalformedEventOverridesTheVerdicts pins the precedence the run
// doc states: a slow-test list that cannot be read exits 2 even when a verdict
// would exit 1, 3 or 4, so no verdict hides the runner's failure. Each row
// exits with its verdict's code when the malformed line is removed. Mutation:
// drop the check that returns 2 before the verdicts, and each row exits with
// its verdict instead.
func TestSlowTestsMalformedEventOverridesTheVerdicts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		action string
		args   []string
		setup  func(h *host)
	}{
		{"a failed package would exit 1", "fail", nil, nil},
		{"a tier over -max-wall would exit 3", "pass", []string{"-max-wall", "1m"}, nil},
		{"an unwritable series would exit 4", "pass", nil, func(h *host) {
			h.open = func(string) (io.WriteCloser, error) { return nil, errors.New("no such device") }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stream := `{"Time":"2026-11-01T14:00:00Z","Action":"pass","Package":"example.com/fx/a","Test":"TestA","Elapsed":6}` + "\n" +
				`{"Action":5,"Package":"example.com/fx/a","Output":"secret-ish text"}` + "\n" +
				`{"Time":"2026-11-01T14:02:00Z","Action":"` + tc.action + `","Package":"example.com/fx/a","Elapsed":7}` + "\n"
			h := fixedHost()
			if tc.setup != nil {
				tc.setup(&h)
			}
			args := []string{"-slow-tests", "-jsonl", filepath.Join(t.TempDir(), "gate-walls.jsonl"), "-run", "r1"}
			args = append(args, tc.args...)
			var out, errOut bytes.Buffer
			if code := run(args, strings.NewReader(stream), &out, &errOut, h); code != 2 {
				t.Errorf("exit code = %d, want 2: a runner failure overrides the verdict", code)
			}
		})
	}
}

// TestSlowTestsTiesGoByPackageThenName pins the order of equal walls: the
// package first, then the test name, so one stream always prints one list.
// Mutation: sort by elapsed alone, and the tie prints in stream order.
func TestSlowTestsTiesGoByPackageThenName(t *testing.T) {
	t.Parallel()
	stream := strings.Join([]string{
		`{"Action":"pass","Package":"example.com/fx/b","Test":"TestZ","Elapsed":6}`,
		`{"Action":"pass","Package":"example.com/fx/a","Test":"TestB","Elapsed":6}`,
		`{"Action":"pass","Package":"example.com/fx/a","Test":"TestA","Elapsed":6}`,
		"",
	}, "\n")
	var out, errOut bytes.Buffer
	if code := run([]string{"-slow-tests"}, strings.NewReader(stream), &out, &errOut, fixedHost()); code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr %q", code, errOut.String())
	}
	want := strings.Join([]string{
		"tierwall: slow tests",
		"tierwall:   example.com/fx/a TestA 6s",
		"tierwall:   example.com/fx/a TestB 6s",
		"tierwall:   example.com/fx/b TestZ 6s",
		"tierwall: tier 0s bar 90s OK",
		"tierwall: host: at=end load1=unavailable loop=0ms",
		"tierwall: cpus: NumCPU=16 GOMAXPROCS=16 cgroup=unreadable",
		"",
	}, "\n")
	if out.String() != want {
		t.Errorf("stdout = %q, want %q", out.String(), want)
	}
}

// TestTestLongerThanItsPackageIsWarnedNotListed pins the check on a fixed
// stream where a package passes in 1.2s and one of its tests reports 39.4s. The
// test cannot outlast its package, so it is not listed: the report warns with
// the package and both figures, and the line after the warning is the raw
// terminal event the figure came from. The exit code stays go test's verdict.
// Mutation: drop the comparison in keepSlow, and the test is listed with no
// warning, so the header is followed by the test line.
func TestTestLongerThanItsPackageIsWarnedNotListed(t *testing.T) {
	t.Parallel()
	const over = `{"Action":"pass","Package":"example.com/fx/a","Test":"TestOver","Elapsed":39.4}`
	stream := strings.Join([]string{
		`{"Action":"run","Package":"example.com/fx/a","Test":"TestOver"}`,
		over,
		`{"Action":"pass","Package":"example.com/fx/a","Elapsed":1.2}`,
		"",
	}, "\n")
	var out, errOut bytes.Buffer
	code := run([]string{"-slow-tests"}, strings.NewReader(stream), &out, &errOut, fixedHost())
	if code != 0 {
		t.Errorf("exit code = %d, want 0: a warning fails nothing", code)
	}
	if errOut.String() != "" {
		t.Errorf("stderr = %q, want nothing", errOut.String())
	}
	want := strings.Join([]string{
		"tierwall: slow tests",
		"tierwall: warning: example.com/fx/a TestOver reports 39.4s inside a package of 1.2s",
		over,
	}, "\n") + "\n"
	if !strings.Contains(out.String(), want) {
		t.Errorf("stdout = %q, want it to hold %q right after the slow-test header", out.String(), want)
	}
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(line, "tierwall:   ") {
			t.Errorf("stdout lists %q as a slow test; a test longer than its package must not be listed", line)
		}
	}
}

// TestSlowTestWithNoPackageElapsedStaysListed pins the case the check cannot
// judge: a slow test whose package never reported an elapsed has nothing to be
// measured against, so it is listed as before, not warned about. Mutation:
// treat a missing package elapsed as zero, and the test is warned about.
func TestSlowTestWithNoPackageElapsedStaysListed(t *testing.T) {
	t.Parallel()
	stream := `{"Action":"pass","Package":"example.com/fx/a","Test":"TestSlow","Elapsed":6}` + "\n"
	var out, errOut bytes.Buffer
	if code := run([]string{"-slow-tests"}, strings.NewReader(stream), &out, &errOut, fixedHost()); code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr %q", code, errOut.String())
	}
	if strings.Contains(out.String(), "tierwall: warning:") {
		t.Errorf("stdout = %q, want no warning without a package elapsed", out.String())
	}
	if !strings.Contains(out.String(), "tierwall:   example.com/fx/a TestSlow 6s\n") {
		t.Errorf("stdout = %q, want TestSlow listed under its package", out.String())
	}
}

// TestCachedPackageIsNeverWarnedOverlong pins the cached shape: go test replays
// a cached package with its tests' old elapsed and a package Elapsed of 0, so
// the package's wall is no measure of them. A 12s test in such a package is
// listed as before and draws no warning. Mutation: drop the cached skip in
// keepSlow, and the 12s test is warned about against a package of 0s.
func TestCachedPackageIsNeverWarnedOverlong(t *testing.T) {
	t.Parallel()
	stream := strings.Join([]string{
		`{"Action":"pass","Package":"example.com/fx/a","Test":"TestSlow","Elapsed":12}`,
		`{"Action":"output","Package":"example.com/fx/a","Output":"ok  \texample.com/fx/a\t(cached)\n"}`,
		`{"Action":"pass","Package":"example.com/fx/a","Elapsed":0}`,
		"",
	}, "\n")
	var out, errOut bytes.Buffer
	if code := run([]string{"-slow-tests"}, strings.NewReader(stream), &out, &errOut, fixedHost()); code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr %q", code, errOut.String())
	}
	if strings.Contains(out.String(), "tierwall: warning:") {
		t.Errorf("stdout = %q, want no overlong warning for a cached package", out.String())
	}
	if !strings.Contains(out.String(), "tierwall:   example.com/fx/a TestSlow 12s\n") {
		t.Errorf("stdout = %q, want TestSlow listed under its cached package", out.String())
	}
}

// phaseStream is one package's go test -json stream for the phases tests: the
// serial lines given, then three tests that pause, run and pass, then the
// package's own pass with a 25s wall.
func phaseStream(serial ...string) string {
	const p = `"Package":"example.com/fx/a"`
	lines := append([]string(nil), serial...)
	lines = append(lines,
		`{"Action":"pause",`+p+`,"Test":"TestParA"}`,
		`{"Action":"pause",`+p+`,"Test":"TestParB"}`,
		`{"Action":"pause",`+p+`,"Test":"TestParC"}`,
		`{"Action":"cont",`+p+`,"Test":"TestParA"}`,
		`{"Action":"cont",`+p+`,"Test":"TestParB"}`,
		`{"Action":"cont",`+p+`,"Test":"TestParC"}`,
		`{"Action":"pass",`+p+`,"Test":"TestParA","Elapsed":8}`,
		`{"Action":"pass",`+p+`,"Test":"TestParB","Elapsed":9}`,
		`{"Action":"pass",`+p+`,"Test":"TestParC","Elapsed":7}`,
		`{"Action":"pass",`+p+`,"Elapsed":25}`,
		"",
	)
	return strings.Join(lines, "\n")
}

// TestPhasesSplitSerialFromParallel pins the phases line on fixed streams. In
// the first, two top-level tests that never pause run 4s and 6s and three
// tests pause, so serial is the 10s of the two and parallel the 15s the rest of
// the 25s wall holds. A subtest's time sits inside its parent's, so the
// subtest does not add to serial. A package whose serial tests outrun its wall
// prints parallel 0s, never a negative. Mutation: count the paused tests as
// serial and the first row reads serial 34s; ignore the pause event and every
// test reads serial; count the subtest and the second row reads serial 13s;
// drop the floor and the third row prints a negative parallel.
func TestPhasesSplitSerialFromParallel(t *testing.T) {
	t.Parallel()
	const p = `"Package":"example.com/fx/a"`
	for _, tc := range []struct {
		name   string
		stream string
		want   string
	}{
		{
			name: "serial tests split from the parallel rest",
			stream: phaseStream(
				`{"Action":"pass",`+p+`,"Test":"TestSerialA","Elapsed":4}`,
				`{"Action":"pass",`+p+`,"Test":"TestSerialB","Elapsed":6}`,
			),
			want: "tierwall: phases example.com/fx/a serial 10s parallel 15s",
		},
		{
			name: "a subtest is counted inside its parent",
			stream: phaseStream(
				`{"Action":"pass",`+p+`,"Test":"TestSerialA/child","Elapsed":3}`,
				`{"Action":"pass",`+p+`,"Test":"TestSerialA","Elapsed":4}`,
				`{"Action":"pass",`+p+`,"Test":"TestSerialB","Elapsed":6}`,
			),
			want: "tierwall: phases example.com/fx/a serial 10s parallel 15s",
		},
		{
			name: "serial past the wall leaves no parallel phase",
			stream: phaseStream(
				`{"Action":"pass",`+p+`,"Test":"TestSerialA","Elapsed":20}`,
				`{"Action":"pass",`+p+`,"Test":"TestSerialB","Elapsed":15}`,
			),
			want: "tierwall: phases example.com/fx/a serial 35s parallel 0s",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out, errOut bytes.Buffer
			code := run([]string{"-slow-tests"}, strings.NewReader(tc.stream), &out, &errOut, fixedHost())
			if code != 0 {
				t.Errorf("exit code = %d, want 0: a passing stream is go test's verdict", code)
			}
			if !strings.Contains(out.String(), tc.want+"\n") {
				t.Errorf("stdout = %q, want it to hold %q", out.String(), tc.want)
			}
		})
	}
}

// TestPhasesNoParallelWithoutTestEvents pins that a package whose stream holds
// no test event has no parallel phase, while its wall still counts as a
// package. The fixed stream is one package's own pass with a 25s wall and
// nothing else. A package with a test event keeps its wall as the phase split
// (the phaseStream cases above). Mutation: drop the tested check and the line
// reads parallel 25s.
func TestPhasesNoParallelWithoutTestEvents(t *testing.T) {
	t.Parallel()
	stream := `{"Action":"pass","Package":"example.com/fx/a","Elapsed":25}` + "\n"
	var out, errOut bytes.Buffer
	code := run([]string{"-slow-tests"}, strings.NewReader(stream), &out, &errOut, fixedHost())
	if code != 0 {
		t.Errorf("exit code = %d, want 0: a passing stream is go test's verdict", code)
	}
	want := "tierwall: phases example.com/fx/a serial 0s parallel 0s\n"
	if !strings.Contains(out.String(), want) {
		t.Errorf("stdout = %q, want it to hold %q", out.String(), want)
	}
}

// TestPhasesTestOutputMarksPackageAsTested pins that a test event without a
// verdict still marks its package as having run tests: the stream holds only a
// test's output line, then the package's 25s pass, so the package keeps its
// wall as parallel. Mutation: mark the package tested only on a verdict and the
// line reads parallel 0s.
func TestPhasesTestOutputMarksPackageAsTested(t *testing.T) {
	t.Parallel()
	stream := strings.Join([]string{
		`{"Action":"output","Package":"example.com/fx/a","Test":"TestRun","Output":"=== RUN   TestRun\n"}`,
		`{"Action":"pass","Package":"example.com/fx/a","Elapsed":25}`,
		"",
	}, "\n")
	var out, errOut bytes.Buffer
	code := run([]string{"-slow-tests"}, strings.NewReader(stream), &out, &errOut, fixedHost())
	if code != 0 {
		t.Errorf("exit code = %d, want 0: a passing stream is go test's verdict", code)
	}
	want := "tierwall: phases example.com/fx/a serial 0s parallel 25s\n"
	if !strings.Contains(out.String(), want) {
		t.Errorf("stdout = %q, want it to hold %q", out.String(), want)
	}
}

// TestPhasesOnlyForTheSlowestThree pins which packages get a phases line: the
// three slowest of a five-package stream, and none without -slow-tests. The
// packages run no tests, so each one's serial and parallel are both 0s: a
// package with no test events has no parallel phase. Mutation: drop the cap
// and all five packages get a line; drop the flag check and the three lines
// print without -slow-tests.
func TestPhasesOnlyForTheSlowestThree(t *testing.T) {
	t.Parallel()
	stream := strings.Join([]string{
		`{"Action":"pass","Package":"example.com/fx/a","Elapsed":50}`,
		`{"Action":"pass","Package":"example.com/fx/b","Elapsed":40}`,
		`{"Action":"pass","Package":"example.com/fx/c","Elapsed":30}`,
		`{"Action":"pass","Package":"example.com/fx/d","Elapsed":20}`,
		`{"Action":"pass","Package":"example.com/fx/e","Elapsed":10}`,
		"",
	}, "\n")
	phaseLines := func(stdout string) string {
		var got []string
		for _, line := range strings.Split(stdout, "\n") {
			if strings.HasPrefix(line, "tierwall: phases ") {
				got = append(got, line)
			}
		}
		return strings.Join(got, "\n")
	}

	var out, errOut bytes.Buffer
	if code := run([]string{"-slow-tests"}, strings.NewReader(stream), &out, &errOut, fixedHost()); code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr %q", code, errOut.String())
	}
	want := strings.Join([]string{
		"tierwall: phases example.com/fx/a serial 0s parallel 0s",
		"tierwall: phases example.com/fx/b serial 0s parallel 0s",
		"tierwall: phases example.com/fx/c serial 0s parallel 0s",
	}, "\n")
	if got := phaseLines(out.String()); got != want {
		t.Errorf("phase lines = %q, want %q", got, want)
	}

	out.Reset()
	if code := run(nil, strings.NewReader(stream), &out, &errOut, fixedHost()); code != 0 {
		t.Fatalf("exit code = %d, want 0 without -slow-tests; stderr %q", code, errOut.String())
	}
	if got := phaseLines(out.String()); got != "" {
		t.Errorf("phase lines without -slow-tests = %q, want none", got)
	}
}

// fileReader serves the files a test names and reports every other path as
// absent, so the cgroup reads never touch the host's /sys.
func fileReader(files map[string]string) func(string) ([]byte, error) {
	return func(path string) ([]byte, error) {
		if s, ok := files[path]; ok {
			return []byte(s), nil
		}
		return nil, fs.ErrNotExist
	}
}

// TestCPULineReportsTheQuota pins the cpus line on a passing run: NumCPU and
// GOMAXPROCS as the host reports them, and the cgroup quota as its file states
// it. A v2 cpu.max is reported as given, max included. Without it the v1 quota
// and period are joined in that order, and a v2 file outranks v1. Mutation:
// drop the v1 read and the third row reads unreadable; swap the two runtime
// fields in cpuLine and the fourth row prints NumCPU=16 GOMAXPROCS=4.
func TestCPULineReportsTheQuota(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		cpus  int
		procs int
		files map[string]string
		want  string
	}{
		{name: "v2 quota", cpus: 16, procs: 16, files: map[string]string{cgroupV2Max: "400000 100000\n"}, want: "400000 100000"},
		{name: "v2 without a quota", cpus: 16, procs: 16, files: map[string]string{cgroupV2Max: "max 100000\n"}, want: "max 100000"},
		{name: "v1 quota and period", cpus: 16, procs: 16, files: map[string]string{cgroupV1Quota: "400000\n", cgroupV1Period: "100000\n"}, want: "400000 100000"},
		{name: "GOMAXPROCS is its own field", cpus: 4, procs: 16, files: map[string]string{cgroupV2Max: "max 100000"}, want: "max 100000"},
		{name: "v2 outranks v1", cpus: 16, procs: 16, files: map[string]string{cgroupV2Max: "200000 100000", cgroupV1Quota: "400000", cgroupV1Period: "100000"}, want: "200000 100000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := fixedHost()
			h.numCPU = func() int { return tc.cpus }
			h.maxProcs = func() int { return tc.procs }
			h.readFile = fileReader(tc.files)
			code, stdout, stderr := runFileWith(t, "pass.jsonl", h)
			if code != 0 {
				t.Errorf("exit code = %d, want 0: the cpus line fails nothing", code)
			}
			if stderr != "" {
				t.Errorf("stderr = %q, want nothing", stderr)
			}
			want := fmt.Sprintf("tierwall: cpus: NumCPU=%d GOMAXPROCS=%d cgroup=%s\n", tc.cpus, tc.procs, tc.want)
			if !strings.HasSuffix(stdout, want) {
				t.Errorf("stdout = %q, want it to end with %q", stdout, want)
			}
		})
	}
}

// TestCPULineWhenTheQuotaIsUnreadable pins the refusal: a quota that cannot be
// read prints cgroup=unreadable and fails nothing, so the exit code stays go
// test's verdict, 0 on a pass and 1 on a fail. A failed read, an empty file and
// a v1 quota without its period all count as unreadable. Mutation: let an
// empty v2 file through and the line reads cgroup= with nothing after it; take
// the v1 quota alone and the half-v1 row prints a quota with no period.
func TestCPULineWhenTheQuotaIsUnreadable(t *testing.T) {
	t.Parallel()
	denied := func(string) ([]byte, error) { return nil, errors.New("permission denied") }
	for _, tc := range []struct {
		name string
		read func(string) ([]byte, error)
	}{
		{name: "every read fails", read: denied},
		{name: "no files", read: fileReader(nil)},
		{name: "empty v2 file", read: fileReader(map[string]string{cgroupV2Max: " \n"})},
		{name: "v1 quota without a period", read: fileReader(map[string]string{cgroupV1Quota: "400000\n"})},
		{name: "v1 period with an empty quota", read: fileReader(map[string]string{cgroupV1Quota: "\n", cgroupV1Period: "100000\n"})},
	} {
		for _, fx := range []struct {
			file string
			want int
		}{{"pass.jsonl", 0}, {"fail.jsonl", 1}} {
			t.Run(tc.name+"/"+fx.file, func(t *testing.T) {
				t.Parallel()
				h := fixedHost()
				h.readFile = tc.read
				code, stdout, stderr := runFileWith(t, fx.file, h)
				if code != fx.want {
					t.Errorf("exit code = %d, want %d: the cpus line leaves go test's verdict alone", code, fx.want)
				}
				if stderr != "" {
					t.Errorf("stderr = %q, want nothing: an unreadable quota fails nothing", stderr)
				}
				if !strings.HasSuffix(stdout, "tierwall: cpus: NumCPU=16 GOMAXPROCS=16 cgroup=unreadable\n") {
					t.Errorf("stdout = %q, want it to end with the unreadable cpus line", stdout)
				}
			})
		}
	}
}

// TestCPUTimeLine pins the cpu time line just before the cpus line, which stays
// last: readable counters, no line for an absent file, and cpu.stat=unreadable
// for a read error, a missing counter, or a non-numeric or negative one.
func TestCPUTimeLine(t *testing.T) {
	t.Parallel()
	const bad = "tierwall: cpu time: cpu.stat=unreadable\n"
	for _, tc := range []struct {
		name, stat string
		readErr    error
		want       string
	}{
		{"readable", "user_usec 2500000\nsystem_usec 1250000\nthrottled_usec 3000000\n", nil, "tierwall: cpu time: user_s=2 system_s=1 throttled_s=3\n"},
		{"absent", "", fs.ErrNotExist, ""},
		{"missing counter", "user_usec 1000000\nsystem_usec 1000000\n", nil, bad},
		{"non-numeric", "user_usec 1000000\nsystem_usec lots\nthrottled_usec 0\n", nil, bad},
		{"negative", "user_usec 1000000\nsystem_usec -1\nthrottled_usec 0\n", nil, bad},
		{"read error", "", errors.New("permission denied"), bad},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := fixedHost()
			h.readFile = func(path string) ([]byte, error) {
				if path != cpuStatPath {
					return nil, fs.ErrNotExist
				}
				return []byte(tc.stat), tc.readErr
			}
			code, stdout, stderr := runFileWith(t, "pass.jsonl", h)
			if code != 0 || stderr != "" {
				t.Errorf("exit code = %d, stderr = %q, want 0 and nothing", code, stderr)
			}
			if !strings.HasSuffix(stdout, tc.want+"tierwall: cpus: NumCPU=16 GOMAXPROCS=16 cgroup=unreadable\n") || tc.want == "" && strings.Contains(stdout, "cpu time:") {
				t.Errorf("stdout = %q, want it to end with %q then the unchanged cpus line", stdout, tc.want)
			}
		})
	}
}

// poleStream is a go test -json stream whose tier wall, first event to last,
// is tier seconds, with one pass event per package at its wall.
func poleStream(tier float64, walls map[string]float64) string {
	at := func(s float64) string {
		return time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC).Add(time.Duration(s * float64(time.Second))).Format(time.RFC3339Nano)
	}
	var b strings.Builder
	fmt.Fprintf(&b, `{"Time":%q,"Action":"start"}`+"\n", at(0))
	for pkg, wall := range walls {
		fmt.Fprintf(&b, `{"Time":%q,"Action":"pass","Package":%q,"Elapsed":%g}`+"\n", at(tier), pkg, wall)
	}
	return b.String()
}

// runPoleStream runs a stream through run on the fixed host and returns the
// exit code and stdout, failing the test on anything written to stderr.
func runPoleStream(t *testing.T, stream string, args ...string) (int, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(args, strings.NewReader(stream), &out, &errOut, fixedHost())
	if errOut.Len() != 0 {
		t.Errorf("stderr = %q, want nothing", errOut.String())
	}
	return code, out.String()
}

const (
	poleDaemon = "github.com/steveyegge/gastown/internal/daemon"
	poleGit    = "github.com/steveyegge/gastown/internal/git"
)

// TestTierwallPoleWarning pins the WARNING line for an 82s package on a 115s
// tier (71 percent), after the tier line. Mutation: drop the call and it goes.
func TestTierwallPoleWarning(t *testing.T) {
	t.Parallel()
	code, stdout := runPoleStream(t, poleStream(115, map[string]float64{poleDaemon: 82, poleGit: 20}))
	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	want := strings.Join([]string{
		"tierwall: " + poleDaemon + " 82s",
		"tierwall: " + poleGit + " 20s",
		"tierwall: tier 115s bar 90s OVER",
		"tierwall: WARNING package " + poleDaemon + " is 71 percent of the tier wall (82s of 115s)",
		"tierwall: host: at=end load1=unavailable loop=0ms",
		"tierwall: cpus: NumCPU=16 GOMAXPROCS=16 cgroup=unreadable",
		"",
	}, "\n")
	if stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
}

// TestTierwallPoleWarningQuiet pins the rows that print no warning: no package
// over 40 percent, one at exactly 40 percent (not over), a zero tier, and a run
// of one package, which is the whole tier and so names no pole. Each exits 0.
// Mutation: compare >= rather than > and the exactly-40 row prints a WARNING.
func TestTierwallPoleWarningQuiet(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		stream string
	}{
		{name: "no package over 40 percent", stream: poleStream(115, map[string]float64{poleDaemon: 30, poleGit: 25})},
		{name: "exactly 40 percent is not over", stream: poleStream(115, map[string]float64{poleDaemon: 46, poleGit: 20})},
		{name: "a zero tier names nothing", stream: poleStream(0, map[string]float64{poleDaemon: 0.5, poleGit: 0.5})},
		{name: "one package is the whole tier", stream: poleStream(100, map[string]float64{poleDaemon: 100})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, stdout := runPoleStream(t, tc.stream)
			if code != 0 {
				t.Errorf("exit code = %d, want 0", code)
			}
			if strings.Contains(stdout, "WARNING") {
				t.Errorf("stdout names a pole, want no WARNING:\n%s", stdout)
			}
		})
	}
}

// TestReport_CrashedPackageKeepsTheHeldOutput: a test binary that panics from a
// goroutine or calls os.Exit gives its package a fail event and its running
// tests none, so their held output (the panic text, the stack, the last line)
// must print before the package's FAIL line; a test with its own verdict prints
// once, and a passing package prints nothing held.
func TestReport_CrashedPackageKeepsTheHeldOutput(t *testing.T) {
	t.Parallel()
	type ev = map[string]any
	run1 := func(test string) ev { return ev{"Action": "run", "Test": test} }
	out := func(test, s string) ev { return ev{"Action": "output", "Test": test, "Output": s} }
	pkgFail := []ev{out("", "FAIL\tp/crash\t0.06s\n"), {"Action": "fail", "Elapsed": 0.06}}
	tests := []struct {
		name   string
		events []ev
		want   string
	}{
		{"a goroutine panic", append([]ev{run1("TestA"), {"Action": "pass", "Test": "TestA"}, run1("TestB"),
			out("TestB", "panic: late goroutine panic\n"), out("TestB", "goroutine 19 [running]:\n")}, pkgFail...),
			"panic: late goroutine panic\ngoroutine 19 [running]:\nFAIL\tp/crash\t0.06s\n"},
		{"os.Exit with two tests open", append([]ev{run1("TestA"), out("TestA", "about to exit\n"), run1("TestB"), out("TestB", "second\n")}, pkgFail...),
			"about to exit\nsecond\nFAIL\tp/crash\t0.06s\n"},
		{"paused tests that held only markers", append([]ev{run1("TestA"), out("TestA", "=== RUN   TestA\n"), run1("TestB"), out("TestB", "=== PAUSE TestB\n")}, pkgFail...), "FAIL\tp/crash\t0.06s\n"},
		{"a test with its own verdict", []ev{run1("TestA"), out("TestA", "--- FAIL: TestA\n"), {"Action": "fail", "Test": "TestA"},
			out("", "FAIL\n"), out("", "FAIL\tp/crash\t0.06s\n"), {"Action": "fail", "Elapsed": 0.06}},
			"--- FAIL: TestA\nFAIL\nFAIL\tp/crash\t0.06s\n"},
		{"a passing package", []ev{run1("TestA"), out("TestA", "held\n"), out("", "ok  \tp/crash\t0.06s\n"), {"Action": "pass", "Elapsed": 0.06}}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var in strings.Builder
			for _, e := range tc.events {
				// Copy the event before naming its package: sibling subtests
				// share the table's maps, and a write to one would race.
				m := make(ev, len(e)+1)
				for k, v := range e {
					m[k] = v
				}
				m["Package"] = "p/crash"
				line, err := json.Marshal(m)
				if err != nil {
					t.Fatal(err)
				}
				in.Write(append(line, '\n'))
			}
			var stdout, stderr bytes.Buffer
			run(nil, strings.NewReader(in.String()), &stdout, &stderr, fixedHost())
			var got strings.Builder
			for _, line := range strings.SplitAfter(stdout.String(), "\n") {
				if !strings.HasPrefix(line, "tierwall:") {
					got.WriteString(line)
				}
			}
			if got.String() != tc.want {
				t.Errorf("output = %q, want %q", got.String(), tc.want)
			}
		})
	}
}
