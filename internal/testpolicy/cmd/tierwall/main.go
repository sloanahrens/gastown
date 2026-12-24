// Command tierwall reads a `go test -json` stream and reports the integration
// tier's wall: one line per package, slowest first, then the tier's own wall
// against a bar.
//
//	make test-integration-wall            # the report on a real tier run
//	go test -json ./... | tierwall        # ad hoc
//
// make test-integration-wall feeds both of that target's go test invocations
// into one run, so the tier line spans them.
//
// Failing tests keep their output and passing ones do not, so a red tier stays
// readable. The exit code is go test's verdict: 1 when anything failed, 0
// otherwise. Wall time depends on host load, so nothing fails on it by
// default (gt-z7qtk); -max-wall turns the tier's wall into a failure on
// request.
//
// -slow-tests lists, after the package lines, each top-level test that took
// tiersweep.SlowTest (5s) or more, under the package that ran it, so a slow
// package can be explained test by test from the gate's log alone (gt-vijwck).
// With -jsonl the same tests are appended to the series as timings lines.
// A test cannot outlast the package that ran it, so a test whose elapsed is
// larger than its package's is kept out of that list and out of the series.
// Instead, after the list, `tierwall: warning: <package> <test> reports <x>s
// inside a package of <y>s` names it, and the line after is the raw go test
// -json event the figure came from, so the gate log shows what the stream
// carried (gt-5bkkl8).
//
// -slow-tests also prints, after that list, a phases line for each of the three
// slowest packages: `tierwall: phases <package> serial <a>s parallel <b>s`. go
// test runs every top-level test that does not call t.Parallel one at a time,
// and releases the paused parallel tests only after them. So serial is the sum
// of the elapsed of the top-level tests that never reported pause, and parallel
// is the package wall minus that sum, floored at 0, and 0 for a package that ran
// no test (gt-0vbi8h).
//
// -jsonl <path> -run <id> also appends one line per package to a series, and
// one per slow test with -slow-tests, so "where does the gate's time go" can be
// read over weeks rather than from one run's report (gt-u0up0). An absolute
// path is used as given; a relative one is taken from the town root the
// checkout sits in, so the gate names the town's series without being told
// where the town is. A package go test served from its result cache is still
// recorded, with "cached": true and no wall_s, because a cache hit measured
// nothing. A run with no town root above it, as in a CI gate, has no file to
// append to: when it is CI (GITHUB_ACTIONS=true) it prints the same lines to
// stdout under `tierwall-series: `, then a notice, so the job log carries the
// series (gt-0fwgr3). The report and the exit code do not change for that: the
// gate's verdict is go test's alone. A series the tool cannot write, and a
// no-town run outside CI, still exit 4, the gate's incomplete-series alarm.
//
// -probe prints `tierwall: host: at=start load1=<n> loop=<n>ms` and exits 0
// without reading stdin; an unreadable load says load1=unavailable. Every
// report prints the same line with at=end beside the report. The loop is one
// fixed single-threaded CPU loop, so a slow loop says the host is slow and a
// steady loop with slow packages says the code (gt-caf5pu).
//
// The last line of the report is the cpus line (cpuLine), which says what CPUs
// the run had, so a gate log shows the limits it ran under (gt-50ujsx). It
// prints on every run and fails nothing.
//
// -actiongraph <file> prints, after the report, the five longest build, link and
// vet actions of a go -debug-actiongraph file, longest first, with start and end
// in seconds from its first start, so the gate log shows what fills the time
// before the packages' tests start (gt-9i86t3). A graph that is missing,
// unreadable or malformed prints one line and changes nothing else. A package
// over 10s also gets a line with its build, link (and ready) and vet actions.
// A graph with no timed build, link or vet actions prints one line saying so.
//
// A package over 40 percent of the tier wall gets a WARNING line after the tier
// line (gt-3k1qoy). It changes no exit code.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/hoststat"
	"github.com/steveyegge/gastown/internal/tiersweep"
	"github.com/steveyegge/gastown/internal/workspace"
)

// maxLine is the longest stdin line read: one event, which carries a whole
// line of test output, so it can be long.
const maxLine = 1 << 20

// slowTier labels the slow-test lines -slow-tests appends to the series. It is
// the gate's unit tier, the only caller that passes the flag; the sweep's tiers
// (shell, integration, race) name their own.
const slowTier = "unit"

// event is the part of a go test -json event this report reads. A package
// that does not build reports through ImportPath and FailedBuild instead of
// Package, and its compiler errors arrive as build-output events.
type event struct {
	Time        time.Time
	Action      string
	Package     string
	Test        string
	Elapsed     float64
	Output      string
	ImportPath  string
	FailedBuild string
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, host{
		now:      time.Now,
		load1:    hostLoad1,
		loop:     cpuLoop,
		town:     townRoot,
		mkdir:    mkdirAll,
		open:     openAppend,
		numCPU:   runtime.NumCPU,
		maxProcs: func() int { return runtime.GOMAXPROCS(0) },
		readFile: os.ReadFile,
		env:      os.Getenv,
	}))
}

// host is what run reads outside the stream: the clock a stream with no
// timestamps is stamped from, the load a series line carries, the town a
// relative series path is taken from, the directory and file the series
// appends through, the CPU facts the report's cpus line prints, and the
// environment that says whether the run is a CI job. main wires the real ones;
// a test injects them, so no test reads the host and every path the series can
// take has a case.
type host struct {
	now   func() time.Time
	load1 func() (float64, bool)
	// loop times the host probe loop; main wires cpuLoop, a test injects one.
	loop func() time.Duration
	// town is the town root a relative -jsonl path is taken from; "" means no
	// town was found.
	town  func() string
	mkdir func(dir string) error
	open  func(path string) (io.WriteCloser, error)
	// numCPU and maxProcs are runtime.NumCPU and runtime.GOMAXPROCS(0).
	numCPU   func() int
	maxProcs func() int
	// readFile reads the cgroup quota files; any read error counts the file as
	// unreadable, and the cpus line says so.
	readFile func(path string) ([]byte, error)
	// env reads the run's environment. A relative -jsonl path with no town
	// root is printed into the log only in CI, which is GITHUB_ACTIONS=true;
	// that variable is not a GT_ variable, so this reads nothing of the town's
	// own configuration.
	env func(string) string
}

// run reads a go test -json stream from stdin and writes the report to
// stdout. The exit code is 1 when any package or test failed, else 3 when
// -max-wall is set and the tier is over it, else 4 when the -jsonl series could
// not be written, else 0. 2 means the runner itself failed, and it overrides
// all of those: a slow-test list that could not be read exits 2 after the
// report, even when a package failed, the tier is over -max-wall, or the series
// could not be written, so the list's failure is not hidden. The series code is
// last among the verdicts so it never hides one: the gate, which keeps go
// test's verdict, reads it as the alarm that the wall series is incomplete.
func run(args []string, stdin io.Reader, stdout, stderr io.Writer, h host) int {
	fs := flag.NewFlagSet("tierwall", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bar := fs.Duration("bar", 90*time.Second, "the wall the tier line is judged against (OK or OVER); it fails nothing")
	maxWall := fs.Duration("max-wall", 0, "exit 3 when the tier is over this wall; 0 turns the check off")
	jsonl := fs.String("jsonl", "", "append one JSON line per package, and one per slow test with -slow-tests, to this file (needs -run); a relative path is taken from the town root, or printed to the log in CI when there is none")
	runID := fs.String("run", "", "the run id each -jsonl line carries")
	slowTests := fs.Bool("slow-tests", false, "list each test of 5s or more under its package, and tag them in -jsonl")
	probe := fs.Bool("probe", false, "print the host line at=start and exit without reading stdin")
	graphFile := fs.String("actiongraph", "", "after the report, print the five longest build, link and vet actions of this go -debug-actiongraph file, and those of each package over 10s")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *probe {
		// The probe is advisory: a failed write to stdout has nowhere better
		// to be reported and must not change anything.
		_, _ = fmt.Fprint(stdout, hostLine("start", h))
		return 0
	}
	if *jsonl != "" && *runID == "" {
		fmt.Fprintln(stderr, "tierwall: -jsonl needs -run <id>: a series line with no run cannot be placed")
		return 2
	}

	// The slow tests come from tiersweep's parser, which reads the whole stream,
	// so with -slow-tests the stream is buffered and read twice: once for the
	// packages, once for the tests. Without the flag it streams, as before.
	in := stdin
	r := newReport(stdout)
	var slowErr error
	var slow []tiersweep.TestTime
	if *slowTests {
		data, err := io.ReadAll(stdin)
		if err != nil {
			fmt.Fprintln(stderr, "tierwall:", err)
			return 2
		}
		in = bytes.NewReader(data)
		_, tests, err := tiersweep.ParseTestJSON(bytes.NewReader(data))
		if err != nil {
			// The walls still print from the tolerant read below, so one bad line
			// drops no wall. The run exits 2 once the report is out, and the list
			// is not printed short of tests. The error names a line number, never
			// the line, so stderr carries no event text. The tolerant read passes
			// the raw line to stdout, as it does without -slow-tests.
			slowErr = err
		} else {
			r.listSlow = true
			slow = tiersweep.SlowTests(tests)
		}
	}
	if err := r.read(in); err != nil {
		fmt.Fprintln(stderr, "tierwall:", err)
		return 2
	}
	// The package walls are known only once the stream is read, so the slow
	// tests are checked against them after it.
	r.keepSlow(slow)
	seriesFailed := false
	var seriesLog string
	if *jsonl != "" {
		// A series that cannot be written is reported on stderr and by exit
		// code 4, and it fails no verdict: the gate's verdict is go test's, and
		// wall time never fails a run. The code is how the gate learns the
		// series is incomplete, since stderr is not something its recipe reads.
		// A relative series with no town root to go in has nowhere to be
		// written, but in CI no town root exists at all, so the series is
		// printed into the job log instead; outside CI that stays the alarm.
		var err error
		seriesLog, err = appendSeries(*jsonl, *runID, r, h, stderr)
		if err != nil {
			fmt.Fprintln(stderr, "tierwall:", err)
			seriesFailed = true
		}
	}
	if err := r.print(*bar, hostLine("end", h), cpuLine(h), cpuTimeLine(h), seriesLog); err != nil {
		fmt.Fprintln(stderr, "tierwall:", err)
		return 2
	}
	if *graphFile != "" {
		printActionGraph(stdout, h.readFile, *graphFile, r.elapsed)
	}
	if slowErr != nil {
		fmt.Fprintln(stderr, "tierwall: slow tests:", slowErr)
		return 2
	}
	switch {
	case r.failed:
		return 1
	case *maxWall > 0 && r.tier() > *maxWall:
		return 3
	case seriesFailed:
		return 4
	default:
		return 0
	}
}

// report holds what the stream is read into: the verdicts seen so far, the
// elapsed time each package reported, and the output whose verdict has not
// arrived. go test -json emits a test's lines before it says whether that
// test passed, so output waits in a bucket until its verdict closes it.
type report struct {
	out io.Writer
	err error

	failed bool
	first  time.Time
	last   time.Time

	tests   map[string][]string // output held per running test, keyed by testKey
	started []string            // testKeys in the order their run events came
	pkgOut  map[string][]string // package-level output held until the package reports
	builds  map[string][]string // build-output held per import path
	elapsed map[string]float64  // each package's pass/fail Elapsed, in seconds
	results map[string]string   // each package's verdict: pass, fail or skip
	cached  map[string]bool     // packages go test served from its result cache

	// firstAt is each package's first event time; the series writes it as the
	// seconds from the stream's first event, and leaves start_s out when zero.
	firstAt map[string]time.Time

	// paused marks the tests that reported pause, which go test emits when one
	// calls t.Parallel. serial sums, per package, the elapsed of its top-level
	// tests that never paused: the phases line reads it. tested marks each
	// package that reported any test event, so the phases line can tell a
	// package that ran tests from one that ran none.
	paused map[string]bool
	serial map[string]time.Duration
	tested map[string]bool

	// listSlow is set by -slow-tests; slow then holds the tests of SlowTest or
	// longer that the list and the series name. overlong holds the slow tests
	// that ran longer than their package, which are warned about instead.
	listSlow bool
	slow     []tiersweep.TestTime
	overlong []tiersweep.TestTime
}

func newReport(out io.Writer) *report {
	return &report{
		out:     out,
		tests:   map[string][]string{},
		pkgOut:  map[string][]string{},
		builds:  map[string][]string{},
		elapsed: map[string]float64{},
		results: map[string]string{},
		cached:  map[string]bool{},
		firstAt: map[string]time.Time{},
		paused:  map[string]bool{},
		serial:  map[string]time.Duration{},
		tested:  map[string]bool{},
	}
}

// write remembers the first write error, so a stdout that went away stops the
// report instead of losing the rest of it silently.
func (r *report) write(s string) {
	if r.err != nil {
		return
	}
	_, r.err = io.WriteString(r.out, s)
}

// keepSlow sorts the slow tests the stream named into the list and the
// overlong set. A test whose package reported an elapsed, and whose own elapsed
// is larger, cannot be a real figure: it is warned about, not listed. A test
// whose package reported no elapsed has nothing to be checked against, so it
// stays in the list. A cached package's elapsed is 0 by go test's rule, not a
// wall, so its tests are never checked against it.
func (r *report) keepSlow(slow []tiersweep.TestTime) {
	for _, tt := range slow {
		if pkgWall, ok := r.elapsed[tt.Package]; ok && !r.cached[tt.Package] && tt.Elapsed > pkgWall {
			r.overlong = append(r.overlong, tt)
			continue
		}
		r.slow = append(r.slow, tt)
	}
}

func (r *report) read(in io.Reader) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64*1024), maxLine)
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			// Not a go test event: a runner that prints its own line, or a
			// diagnostic go wrote to stdout. Pass it through — dropping a
			// line is how a red run loses the reason it was red.
			r.write(line + "\n")
			continue
		}
		r.handle(e)
	}
	return sc.Err()
}

// cachedLine reports whether a package line is go test's cached verdict: the
// third field is "(cached)", with or without a coverage figure after it.
func cachedLine(line string) bool {
	f := strings.Fields(line)
	return len(f) >= 3 && f[2] == "(cached)"
}

func (r *report) handle(e event) {
	if !e.Time.IsZero() {
		if r.first.IsZero() {
			r.first = e.Time
		}
		r.last = e.Time
	}
	// The package's first event, of any action, fixes when it started; a later
	// event never replaces it, and an untimed first event leaves it zero.
	if e.Package != "" {
		if _, ok := r.firstAt[e.Package]; !ok {
			r.firstAt[e.Package] = e.Time
		}
	}
	if e.Test != "" {
		r.tested[e.Package] = true
	}
	switch e.Action {
	case "build-output":
		r.builds[e.ImportPath] = append(r.builds[e.ImportPath], e.Output)
	case "output":
		switch {
		case e.Package == "":
			r.builds[e.ImportPath] = append(r.builds[e.ImportPath], e.Output)
		case e.Test == "":
			// A cached package says so on its own "ok  \t<pkg>\t(cached)" line,
			// which may carry a coverage figure. A test's output never reaches
			// this branch, so a test that prints the word cannot mark its package.
			if cachedLine(e.Output) {
				r.cached[e.Package] = true
			}
			r.pkgOut[e.Package] = append(r.pkgOut[e.Package], e.Output)
		default:
			key := testKey(e.Package, e.Test)
			r.tests[key] = append(r.tests[key], e.Output)
		}
	case "run":
		if e.Test != "" {
			r.started = append(r.started, testKey(e.Package, e.Test))
		}
	case "pause":
		if e.Test != "" {
			r.paused[testKey(e.Package, e.Test)] = true
		}
	case "pass", "fail", "skip":
		r.verdict(e)
	}
}

// verdict closes the bucket that a package's or a test's event ends, printing
// it when the verdict is a failure. A top-level test that never paused ran in
// go test's serial phase, so its elapsed joins the package's serial sum; a
// subtest's time sits inside its parent's and is not counted again.
func (r *report) verdict(e event) {
	if e.Test != "" {
		key := testKey(e.Package, e.Test)
		lines := r.tests[key]
		delete(r.tests, key)
		if !r.paused[key] && !strings.Contains(e.Test, "/") {
			r.serial[e.Package] += seconds(e.Elapsed)
		}
		delete(r.paused, key)
		if e.Action == "fail" {
			r.failed = true
			r.printLines(lines)
		}
		return
	}
	lines := r.pkgOut[e.Package]
	delete(r.pkgOut, e.Package)
	r.results[e.Package] = e.Action
	if e.Action == "skip" {
		// A package with no test files ran nothing and earns no line in the
		// report. It is still a package the run covered, so the series keeps
		// it, at its zero wall.
		return
	}
	r.elapsed[e.Package] = e.Elapsed
	if e.Action == "fail" {
		r.failed = true
		// A binary that panicked from a goroutine or called os.Exit never gave its
		// running tests a verdict: their held output is the crash, so it prints
		// first, in the order the tests started. A test holding only go test's
		// markers prints nothing, so thousands of paused tests do not bury the panic.
		for _, key := range r.started {
			if strings.HasPrefix(key, e.Package+"\x00") {
				if holdsContext(r.tests[key]) {
					r.printLines(r.tests[key])
				}
				delete(r.tests, key)
			}
		}
		r.printLines(lines)
		r.printLines(r.builds[e.FailedBuild])
	}
	delete(r.builds, e.FailedBuild)
}

// print writes the per-package lines, slowest first, then the tier line, then
// seriesLog, hostLine, cpuTime, then cpus, the last line cpuLine renders. Ties
// go by package name, so one stream always prints one report. seriesLog is
// empty for every run whose series reached its file; the cpus line ends the
// report.
func (r *report) print(bar time.Duration, hostLn, cpus, cpuTime, seriesLog string) error {
	pkgs := make([]string, 0, len(r.elapsed))
	for pkg := range r.elapsed {
		pkgs = append(pkgs, pkg)
	}
	sort.Slice(pkgs, func(i, j int) bool {
		if a, b := r.elapsed[pkgs[i]], r.elapsed[pkgs[j]]; a != b {
			return a > b
		}
		return pkgs[i] < pkgs[j]
	})
	for _, pkg := range pkgs {
		r.write(fmt.Sprintf("tierwall: %s %s\n", pkg, secs(seconds(r.elapsed[pkg]))))
	}
	if r.listSlow {
		// The header prints even when no test was slow, so an empty list reads
		// as a check that ran and found nothing, not as a flag left off.
		r.write("tierwall: slow tests\n")
		for _, tt := range slowest(r.slow) {
			r.write(fmt.Sprintf("tierwall:   %s %s %s\n", tt.Package, tt.Test, secs(seconds(tt.Elapsed))))
		}
		for _, tt := range slowest(r.overlong) {
			r.write(fmt.Sprintf("tierwall: warning: %s %s reports %s inside a package of %s\n",
				tt.Package, tt.Test, secs(seconds(tt.Elapsed)), secs(seconds(r.elapsed[tt.Package]))))
			r.write(tt.Raw + "\n")
		}
		r.phases(pkgs)
	}
	verdict := "OK"
	if r.tier() > bar {
		verdict = "OVER"
	}
	r.write(fmt.Sprintf("tierwall: tier %s bar %s %s\n", secs(r.tier()), secs(bar), verdict))
	r.poleWarnings(pkgs)
	r.write(seriesLog)
	r.write(hostLn)
	r.write(cpuTime)
	r.write(cpus)
	return r.err
}

// poleWarnPercent is the share of the tier wall one package may take before
// the report names it as the pole (gt-3k1qoy).
const poleWarnPercent = 40

// poleWarnings writes a WARNING line per package over poleWarnPercent of the
// tier wall, slowest first. A zero tier or a single package names none.
func (r *report) poleWarnings(pkgs []string) {
	tier := r.tier()
	if tier <= 0 || len(pkgs) < 2 {
		return
	}
	for _, pkg := range pkgs {
		wall := seconds(r.elapsed[pkg])
		if int64(wall)*100 <= int64(tier)*poleWarnPercent {
			continue
		}
		r.write(fmt.Sprintf("tierwall: WARNING package %s is %d percent of the tier wall (%s of %s)\n",
			pkg, int64(wall)*100/int64(tier), secs(wall), secs(tier)))
	}
}

// cgroup quota files: the v2 unified file, then the v1 CPU controller's quota
// and period. A missing or empty file is not a quota.
const (
	cgroupV2Max    = "/sys/fs/cgroup/cpu.max"
	cgroupV1Quota  = "/sys/fs/cgroup/cpu/cpu.cfs_quota_us"
	cgroupV1Period = "/sys/fs/cgroup/cpu/cpu.cfs_period_us"
)

// cpuLine is the report's last line: the CPUs the run had, as Go counts them
// (NumCPU and GOMAXPROCS) and as the cgroup quota states them.
func cpuLine(h host) string {
	return fmt.Sprintf("tierwall: cpus: NumCPU=%d GOMAXPROCS=%d cgroup=%s\n",
		h.numCPU(), h.maxProcs(), cgroupCPU(h.readFile))
}

// hostLine is one host probe reading: load1 and loop time at run point at. An
// unreadable load says unavailable and fails nothing.
func hostLine(at string, h host) string {
	load := "unavailable"
	if v, ok := h.load1(); ok {
		load = strconv.FormatFloat(v, 'f', -1, 64)
	}
	return fmt.Sprintf("tierwall: host: at=%s load1=%s loop=%dms\n", at, load, h.loop().Milliseconds())
}

// cpuLoopIters fixes the host probe's single-threaded work at about 100 ms on
// an idle core. The count is an estimate, not a measurement: it has not been
// timed on any host, so read the start and end loop times against each other,
// not against 100 ms.
const cpuLoopIters = 40_000_000

// cpuLoop times the fixed loop; main wires it into host.loop and tests inject
// a duration instead.
func cpuLoop() time.Duration {
	start := time.Now()
	x := uint64(0x9e3779b97f4a7c15)
	for i := 0; i < cpuLoopIters; i++ {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		x += uint64(i)
	}
	runtime.KeepAlive(x)
	return time.Since(start)
}

// cpuStatPath is the job container's cgroup v2 CPU accounting file.
const cpuStatPath = "/sys/fs/cgroup/cpu.stat"

// cpuTimeUnreadable is the cpu time line when cpu.stat cannot be read.
const cpuTimeUnreadable = "tierwall: cpu time: cpu.stat=unreadable\n"

// cpuTimeLine is the line immediately before the cpus line: the job container's
// user, system and throttled CPU seconds, in whole seconds, from cpu.stat's
// user_usec, system_usec and throttled_usec counters. The counters cover the
// container since it started, lint and build included; that they count this job
// only, through a private cgroup namespace, is expected and not verified. An
// absent cpu.stat prints no line, and one that cannot be read, lacks a counter,
// or carries a non-numeric or negative one prints cpu.stat=unreadable.
func cpuTimeLine(h host) string {
	b, err := h.readFile(cpuStatPath)
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	if err != nil {
		return cpuTimeUnreadable
	}
	vals := map[string]int64{}
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			switch f[0] {
			case "user_usec", "system_usec", "throttled_usec":
				usec, err := strconv.ParseInt(f[1], 10, 64)
				if err != nil || usec < 0 {
					return cpuTimeUnreadable
				}
				vals[f[0]] = usec
			}
		}
	}
	if len(vals) != 3 {
		return cpuTimeUnreadable
	}
	return fmt.Sprintf("tierwall: cpu time: user_s=%d system_s=%d throttled_s=%d\n", vals["user_usec"]/1_000_000, vals["system_usec"]/1_000_000, vals["throttled_usec"]/1_000_000)
}

// cgroupCPU is the CPU quota the cgroup gives, as the file states it: the v2
// cpu.max content, else the v1 quota and period joined by a space, else
// "unreadable". A read that fails or comes back empty falls through to the
// next source.
func cgroupCPU(read func(path string) ([]byte, error)) string {
	if v, ok := readField(read, cgroupV2Max); ok {
		return v
	}
	quota, qok := readField(read, cgroupV1Quota)
	period, pok := readField(read, cgroupV1Period)
	if qok && pok {
		return quota + " " + period
	}
	return "unreadable"
}

// readField reads one file and returns its content trimmed, and whether there
// was any content to read.
func readField(read func(path string) ([]byte, error), path string) (string, bool) {
	b, err := read(path)
	if err != nil {
		return "", false
	}
	v := strings.TrimSpace(string(b))
	return v, v != ""
}

// phasesShown is how many of the slowest packages -slow-tests splits into a
// serial and a parallel phase.
const phasesShown = 3

// phases writes, for the slowest packages in pkgs (already slowest first), the
// serial and parallel phases of each package's wall. Parallel is the wall less
// the serial sum, floored at 0: a serial sum that outruns the wall reads as no
// parallel phase, not a negative one. A package with no test events has no
// parallel phase at all, so its parallel is 0.
func (r *report) phases(pkgs []string) {
	for i, pkg := range pkgs {
		if i == phasesShown {
			break
		}
		serial := r.serial[pkg]
		var parallel time.Duration
		if r.tested[pkg] {
			parallel = seconds(r.elapsed[pkg]) - serial
		}
		if parallel < 0 {
			parallel = 0
		}
		r.write(fmt.Sprintf("tierwall: phases %s serial %s parallel %s\n", pkg, secs(serial), secs(parallel)))
	}
}

// slowest returns the tests slowest first, ties by package and then test name,
// so one stream always prints one list. It sorts a copy and leaves tests as
// they were.
func slowest(tests []tiersweep.TestTime) []tiersweep.TestTime {
	out := append([]tiersweep.TestTime(nil), tests...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Elapsed != out[j].Elapsed {
			return out[i].Elapsed > out[j].Elapsed
		}
		if out[i].Package != out[j].Package {
			return out[i].Package < out[j].Package
		}
		return out[i].Test < out[j].Test
	})
	return out
}

// tier is the wall from the first event read to the last, which spans every
// go test invocation that fed this stream.
func (r *report) tier() time.Duration {
	if r.first.IsZero() || r.last.IsZero() {
		return 0
	}
	return r.last.Sub(r.first)
}

// wallLine is one package's wall in one run: the JSON object -jsonl appends.
// wall_s is left out for a package served from go test's result cache, and
// cached marks that line, so a reader never takes a cache hit's zero for a
// measured wall. load1 is left out when the host reports none, so a line never
// carries a load it did not read. start_s is the package's first event measured
// from the stream's first, rounded to 0.1 s, so a log shows which packages
// waited on a build; it is left out when the package's events carry no time.
type wallLine struct {
	TS     time.Time `json:"ts"`
	Run    string    `json:"run"`
	Pkg    string    `json:"pkg"`
	WallS  *float64  `json:"wall_s,omitempty"`
	StartS *float64  `json:"start_s,omitempty"`
	Result string    `json:"result"`
	Load1  *float64  `json:"load1,omitempty"`
	Cached bool      `json:"cached,omitempty"`
}

// series renders one line per package the stream reported a verdict for,
// sorted by package so one stream always renders one file, then one timings
// line per slow test when -slow-tests listed any. ts is the run's own
// start, the stream's first event, and start_s is the package's first event
// measured from it; a stream with no timestamps is stamped from the clock, and
// its packages carry no start_s. The load is read once for the run, and left
// out when the host reports none. A cached package keeps its line and its
// verdict but carries no wall: go test reported no time for it.
func (r *report) series(runID string, h host) ([]byte, error) {
	pkgs := make([]string, 0, len(r.results))
	for pkg := range r.results {
		pkgs = append(pkgs, pkg)
	}
	if len(pkgs) == 0 {
		return nil, nil
	}
	sort.Strings(pkgs)
	ts := r.first
	if ts.IsZero() {
		ts = h.now()
	}
	var load *float64
	if v, ok := h.load1(); ok {
		load = &v
	}
	var lines []any
	for _, pkg := range pkgs {
		var wall *float64
		if !r.cached[pkg] {
			w := r.elapsed[pkg]
			wall = &w
		}
		var start *float64
		if t, ok := r.firstAt[pkg]; ok && !t.IsZero() && !r.first.IsZero() {
			s := t.Sub(r.first).Round(100 * time.Millisecond).Seconds()
			start = &s
		}
		lines = append(lines, wallLine{
			TS:     ts,
			Run:    runID,
			Pkg:    pkg,
			WallS:  wall,
			StartS: start,
			Result: r.results[pkg],
			Load1:  load,
			Cached: r.cached[pkg],
		})
	}
	// A slow test follows the packages in timings.jsonl's own format, with its
	// kind set, so a reader of walls skips it (tiersweep.ParseWalls).
	for _, tt := range slowest(r.slow) {
		lines = append(lines, tiersweep.TestTimingOf(slowTier, tt.Package, tt))
	}
	var buf bytes.Buffer
	for _, v := range lines {
		line, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}

// appendSeries renders the run's series and appends it to the file -jsonl
// names. A stream with no package verdicts appends nothing and says so: an
// empty run must not read as a run with nothing slow to report. An absolute
// path is taken as given; a relative one is joined to the town root, so the
// gate names the town's series without knowing where the town is. A relative
// path with no town root above it, as in a CI gate, has nowhere to be written:
// when the run is CI the series is returned as the text to print into the job
// log; outside CI that is still the incomplete-series alarm, an error the
// caller turns into exit 4.
func appendSeries(path, runID string, r *report, h host, stderr io.Writer) (string, error) {
	data, err := r.series(runID, h)
	if err != nil {
		return "", err
	}
	if len(data) == 0 {
		fmt.Fprintf(stderr, "tierwall: no package events in the stream; nothing appended to %s\n", path)
		return "", nil
	}
	if !filepath.IsAbs(path) {
		town := h.town()
		if town == "" {
			if h.env("GITHUB_ACTIONS") == "true" {
				return seriesLogText(path, data), nil
			}
			return "", fmt.Errorf("%s is relative and no town root was found above the checkout; nothing appended", path)
		}
		path = filepath.Join(town, path)
	}
	return "", appendLines(path, data, h.mkdir, h.open)
}

// seriesLogPrefix marks each series line printed into the log in place of a
// file.
const seriesLogPrefix = "tierwall-series: "

// seriesLogText is the series printed into the job log when a CI run has no
// town root to append it to: every line the file would have carried, each under
// seriesLogPrefix, then the notice that says where they went and why. The
// prefix keeps the lines out of the report's own line shapes, and out of
// internal/land's gate-log parser, which reads tierwall: lines.
func seriesLogText(path string, data []byte) string {
	var b strings.Builder
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		b.WriteString(seriesLogPrefix)
		b.WriteString(line)
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "tierwall: no town root was found, so the wall series above went into this log instead of %s\n", path)
	return b.String()
}

// appendLines appends data to path in one write, opened O_APPEND so two runs
// writing at once cannot interleave their lines. The parent directory is
// created first: the town's runtime directory need not exist before the first
// run records.
func appendLines(path string, data []byte, mkdir func(string) error, open func(string) (io.WriteCloser, error)) error {
	if err := mkdir(filepath.Dir(path)); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	f, err := open(path)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	_, werr := f.Write(data)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return fmt.Errorf("%s: %w", path, werr)
	}
	return nil
}

// openAppend opens path for appending, creating it.
func openAppend(path string) (io.WriteCloser, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
}

// mkdirAll makes a series file's directory, creating it when the town's
// runtime directory does not exist yet.
func mkdirAll(dir string) error {
	return os.MkdirAll(dir, 0o755)
}

// hostLoad1 reads the host's 1-minute load average, the number a slow wall is
// read against, through the host reading the rest of the town uses (gt-auiji).
func hostLoad1() (float64, bool) {
	load1, _, _ := hoststat.SampleLoad(context.Background())
	if load1 == nil {
		return 0, false
	}
	return *load1, true
}

// townRoot is the town the checkout sits in, or "" when there is none. It
// reads no environment of its own: the town walk is workspace.Find, whose only
// read is the test harness's GT_TEST_FORBIDDEN_TOWN_ROOT guard. The town is the
// outermost ancestor holding mayor/town.json. The working directory answers
// for a gate run inside the town (a polecat worktree); a landing's throwaway
// worktree sits outside the town, so when the directory finds nothing the
// repository it belongs to is asked instead.
func townRoot() string {
	return townRootAt(os.Getwd, gitCommonDir)
}

// townRootAt is townRoot over the working-directory and git readers it uses,
// so a test reads a tree it built rather than the host.
func townRootAt(getwd func() (string, error), commonDir func() (string, error)) string {
	if cwd, err := getwd(); err == nil {
		if town := townAbove(cwd); town != "" {
			return town
		}
	}
	gitDir, err := commonDir()
	if err != nil {
		return ""
	}
	// The common dir is <repo>/.git for a checkout and a worktree alike, so
	// the repository is its parent.
	return townAbove(filepath.Dir(gitDir))
}

// townAbove returns the outermost ancestor of dir holding mayor/town.json, or
// "" when none does. The outermost marker is the town: a rig can carry a
// mayor/ of its own (gt-y3pgh.2).
func townAbove(dir string) string {
	root, err := workspace.Find(dir)
	if err != nil || root == "" {
		return ""
	}
	if _, err := os.Stat(filepath.Join(root, workspace.PrimaryMarker)); err != nil {
		return ""
	}
	return root
}

// gitTimeout bounds the one git call the town lookup makes: a repository that
// cannot answer costs the series, never the run.
const gitTimeout = 2 * time.Second

// gitCommonDir is the repository's shared .git directory, which a linked
// worktree points at even when its own directory sits outside the town.
func gitCommonDir() (string, error) {
	return gitCommonDirFrom(runGitRevParse)
}

// gitCommonDirFrom is gitCommonDir over the command it runs, so a test can
// drive the failure path without a repository.
func gitCommonDirFrom(run func() ([]byte, error)) (string, error) {
	out, err := run()
	if err != nil {
		return "", fmt.Errorf("git rev-parse --git-common-dir: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// runGitRevParse runs the one git command the town lookup makes. It is bounded
// so a repository that cannot answer costs the series, never the run.
func runGitRevParse() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	return exec.CommandContext(ctx, "git", "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
}

func (r *report) printLines(lines []string) {
	for _, line := range lines {
		r.write(line)
	}
}

// holdsContext reports whether held lines hold anything besides go test's own
// markers (=== RUN, PAUSE, CONT, NAME), such as a panic, a log line or a failure.
func holdsContext(lines []string) bool {
	for _, line := range lines {
		if !strings.HasPrefix(line, "=== RUN ") && !strings.HasPrefix(line, "=== PAUSE ") &&
			!strings.HasPrefix(line, "=== CONT ") && !strings.HasPrefix(line, "=== NAME ") {
			return true
		}
	}
	return false
}

// testKey keeps one package's TestFoo out of another's bucket. NUL cannot
// appear in either half.
func testKey(pkg, test string) string {
	return pkg + "\x00" + test
}

// seconds reads a go test event's Elapsed, which is in seconds, as a
// Duration.
func seconds(elapsed float64) time.Duration {
	return time.Duration(elapsed * float64(time.Second))
}

// secs renders a wall in seconds at the tenth of a second this report is read
// at: 90s, 203.4s, 0.8s.
func secs(d time.Duration) string {
	s := strconv.FormatFloat(d.Round(100*time.Millisecond).Seconds(), 'f', 1, 64)
	return strings.TrimSuffix(s, ".0") + "s"
}

// actionGraphTop is how many of the longest actions -actiongraph prints.
const actionGraphTop = 5

// graphAction is the part of one action in the go command's -debug-actiongraph
// file that -actiongraph reads; the file is a JSON array of these. A zero
// TimeStart is an action that never ran, such as a cache hit.
type graphAction struct {
	Mode, Package                  string
	TimeReady, TimeStart, TimeDone time.Time
}

// actionGraphWall is the test wall over which -actiongraph names a package's
// build, link and vet actions: the wait before its tests start.
const actionGraphWall = 10 * time.Second

// printActionGraph prints the longest build, link and vet actions of a graph
// file, longest first, each with its start and end in seconds from the first
// start of any action that ran, then a line for each package in walls whose
// wall is over actionGraphWall. A graph that is missing, unreadable or
// malformed prints one line and nothing else: the exit code never depends on it.
// A graph with no timed build, link or vet actions prints one line naming the file.
func printActionGraph(out io.Writer, readFile func(string) ([]byte, error), path string, walls map[string]float64) {
	data, err := readFile(path)
	if err != nil {
		what := "unreadable"
		if errors.Is(err, fs.ErrNotExist) {
			what = "missing"
		}
		fmt.Fprintf(out, "tierwall: actiongraph: %s is %s\n", path, what)
		return
	}
	var acts []graphAction
	if json.Unmarshal(data, &acts) != nil || acts == nil {
		fmt.Fprintf(out, "tierwall: actiongraph: %s is malformed\n", path)
		return
	}
	var first time.Time
	var timed []graphAction
	for _, a := range acts {
		if a.TimeStart.IsZero() || a.TimeDone.IsZero() {
			continue
		}
		if first.IsZero() || a.TimeStart.Before(first) {
			first = a.TimeStart
		}
		if a.Mode == "build" || a.Mode == "link" || a.Mode == "vet" {
			timed = append(timed, a)
		}
	}
	if len(timed) == 0 {
		fmt.Fprintf(out, "tierwall: actiongraph: %s has no timed build, link or vet actions\n", path)
		return
	}
	took := func(a graphAction) time.Duration { return a.TimeDone.Sub(a.TimeStart) }
	sort.SliceStable(timed, func(i, j int) bool { return took(timed[i]) > took(timed[j]) })
	top := timed
	if len(top) > actionGraphTop {
		top = top[:actionGraphTop]
	}
	for _, a := range top {
		fmt.Fprintf(out, "tierwall: actiongraph: %s %s start=%s end=%s took=%s\n",
			a.Mode, a.Package, secs(a.TimeStart.Sub(first)), secs(a.TimeDone.Sub(first)), secs(took(a)))
	}
	printPackageActions(out, timed, first, walls)
}

// printPackageActions prints, for each package over actionGraphWall, its build,
// link and vet actions, from the one that finished last per mode, in seconds
// from first. A mode the graph does not hold is left out of the line. For
// build, an action of a test main (a package ending in .test) is skipped: go
// compiles p.test after p, and build names p's own compile.
// An external test package (a package ending in _test) compiles after p too,
// so its build is skipped as well.
func printPackageActions(out io.Writer, acts []graphAction, first time.Time, walls map[string]float64) {
	last := map[string]map[string]graphAction{}
	for _, a := range acts {
		if a.Mode == "build" && strings.HasSuffix(a.Package, ".test") {
			continue
		}
		if a.Mode == "build" && strings.HasSuffix(a.Package, "_test") {
			continue
		}
		pkg := testPackageOf(a.Package)
		if seconds(walls[pkg]) <= actionGraphWall {
			continue
		}
		if last[pkg] == nil {
			last[pkg] = map[string]graphAction{}
		}
		if prev, ok := last[pkg][a.Mode]; !ok || a.TimeDone.After(prev.TimeDone) {
			last[pkg][a.Mode] = a
		}
	}
	var pkgs []string
	for pkg := range last {
		pkgs = append(pkgs, pkg)
	}
	sort.Slice(pkgs, func(i, j int) bool {
		if walls[pkgs[i]] != walls[pkgs[j]] {
			return walls[pkgs[i]] > walls[pkgs[j]]
		}
		return pkgs[i] < pkgs[j]
	})
	for _, pkg := range pkgs {
		line := "tierwall: actiongraph: " + pkg
		for _, mode := range []string{"build", "link", "vet"} {
			a, ok := last[pkg][mode]
			if !ok {
				continue
			}
			ready := ""
			if mode == "link" && !a.TimeReady.IsZero() {
				ready = " ready=" + secs(a.TimeReady.Sub(first))
			}
			line += fmt.Sprintf(" %s%s start=%s end=%s", mode, ready,
				secs(a.TimeStart.Sub(first)), secs(a.TimeDone.Sub(first)))
		}
		fmt.Fprintln(out, line)
	}
}

// testPackageOf maps a graph action's package to its wall's key: the test
// binary p.test and the external tests p_test both report under p.
func testPackageOf(importPath string) string {
	return strings.TrimSuffix(strings.TrimSuffix(importPath, ".test"), "_test")
}
