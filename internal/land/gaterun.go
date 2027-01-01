package land

import (
	"cmp"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// GateRun is one gate run's record. ParseGateRunLog fills the stage, verdict, vet, check,
// cached-package, load and count fields from the run's job log; the other fields are set by whatever
// records the run, not by the parser.
type GateRun struct {
	TS           time.Time        `json:"ts"`
	Rig          string           `json:"rig"`
	Bead         string           `json:"bead"`
	SHA          string           `json:"sha"`
	RunID        string           `json:"run_id"`
	QueueS       float64          `json:"queue_s"`
	RunS         float64          `json:"run_s"`
	SetupS       float64          `json:"setup_s"`
	LintS        float64          `json:"lint_s"`
	BuildS       float64          `json:"build_s"`
	UnitWallS    float64          `json:"unit_wall_s"` // wall of the whole make gate run as its verdict line reports it, not the unit tier; the tier's own time is TierS (tier_s). The name is kept because stored rows and the metrics column carry it.
	VetS         float64          `json:"vet_s"`
	TierS        float64          `json:"tier_s"`
	TierBarS     float64          `json:"tier_bar_s"`
	Over         bool             `json:"over"`
	PolePkg      string           `json:"pole_pkg"`
	PoleS        float64          `json:"pole_s"`
	Packages     []GateRunPackage `json:"packages"`
	PackageCount int              `json:"package_count"`
	SlowTests    []GateRunTest    `json:"slow_tests"`
	// SlowTestsDropped is the count of slow tests a capped row left out of SlowTests.
	SlowTestsDropped int    `json:"slow_tests_dropped"`
	NumCPU           int    `json:"num_cpu"`
	GOMAXPROCS       int    `json:"gomaxprocs"`
	Cgroup           string `json:"cgroup"`
	// Passed is false for an explicit FAILED verdict and for a log with no verdict line.
	Passed              bool  `json:"passed"`
	RunningRuns         int   `json:"running_runs"`
	RunnerPeriods       int64 `json:"runner_periods"`
	RunnerThrottled     int64 `json:"runner_throttled"`
	RunnerThrottledUsec int64 `json:"runner_throttled_usec"`
	// RunnerUsageUsec is the runner container's cumulative CPU time used; a row written before it existed reads 0, and -1 means the reading was not taken.
	RunnerUsageUsec int64 `json:"runner_usage_usec"`
	// The runner's cumulative stall totals in microseconds: some and full CPU, some and full
	// memory. A row written before they existed reads 0, and -1 means the reading was not taken.
	RunnerCPUSomeUsec    int64 `json:"runner_cpu_some_usec"`
	RunnerCPUFullUsec    int64 `json:"runner_cpu_full_usec"`
	RunnerMemorySomeUsec int64 `json:"runner_memory_some_usec"`
	RunnerMemoryFullUsec int64 `json:"runner_memory_full_usec"`

	Checks map[string]float64 `json:"checks,omitempty"`

	// CachedPkgs is how many packages go test served from its result cache: the unit tier's
	// "(cached)" ok lines plus the tierwall series lines marked cached.
	CachedPkgs int `json:"cached_pkgs"`

	// Load1 is the host's one-minute load average the gate's tierwall run sampled, from the first
	// series line with a reading. Tierwall samples it when it renders the series, after the unit
	// tier's test stream has ended, not at the start. Nil when no reading is kept.
	Load1 *float64 `json:"load1,omitempty"`
	// FailedCheck is the check a failed run names: the FAILED line's stage, or the make
	// target of its Error line when no FAILED line named one. Empty on a pass; old rows read "".
	FailedCheck string `json:"failed_check,omitempty"`
	// Print-only check counts; each is nil when the log has no such line, so absent differs from zero.
	RedBasePassing      *int `json:"redbase_passing,omitempty"`
	RedBaseNoResult     *int `json:"redbase_no_result,omitempty"`
	ReturnCallSites     *int `json:"return_call_sites,omitempty"`
	ReturnCallNotDriven *int `json:"return_call_not_driven,omitempty"`
	// FailedTests are the tests a failed job log named, FailedTestsDropped the count past
	// failedTestsKept, and FailedTestsRead tells named, none_named or log_unreadable.
	// record sets all three from the candidate result; ParseGateRunLog leaves them zero.
	FailedTests        []FailedTest `json:"failed_tests,omitempty"`
	FailedTestsDropped int          `json:"failed_tests_dropped,omitempty"`
	FailedTestsRead    string       `json:"failed_tests_read,omitempty"`
	// Runner is the first runs_on label of the run's first job: "unknown" when the
	// job read failed or the label is missing or empty, and empty when the run was not read.
	Runner string `json:"runner,omitempty"`
}

// gateRunPackagesKept is how many packages a row stores: the slowest. The tier lists every
// package (366 on 2026-11-22, 64 bytes each, 96% of a 24 KB row) and nothing reads the list back;
// the pole is read from the full list before the cut, and PackageCount says how many there were.
const gateRunPackagesKept = 20

// gateRunSlowTestsMax is how many slow tests a row keeps. The parser keeps the first in log
// order and counts the rest in SlowTestsDropped.
const gateRunSlowTestsMax = 200

// gateRunChecksKept is how many branch checks a row stores: the names it saw first.
const gateRunChecksKept = 32

// gateRunTextMax bounds a gate-run row's text fields. The parser copies log text, so a long
// package, test or cgroup line is cut: 256 is well past the longest real one (a 68-byte import
// path, a 91-byte test name) and keeps the row small.
const gateRunTextMax = 256

// gateRunText is s cut to gateRunTextMax bytes on a rune boundary: a rune the cut would split is
// dropped whole, so the kept text is valid UTF-8 and no longer than the limit.
func gateRunText(s string) string {
	if len(s) <= gateRunTextMax {
		return s
	}
	cut := gateRunTextMax
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// GateRunPackage is one package's wall time.
type GateRunPackage struct {
	Pkg string  `json:"pkg"`
	S   float64 `json:"s"`
}

// GateRunTest is one slow test's wall time, under the package that ran it.
type GateRunTest struct {
	Pkg  string  `json:"pkg"`
	Test string  `json:"test"`
	S    float64 `json:"s"`
}

// gateWallRE reads the wall seconds off a verdict line: "after 139s wall" or "PASSED in 139s wall".
var gateWallRE = regexp.MustCompile(`(?:after|PASSED in) (\d+)s wall`)

// gateCheckRE reads a branch check's line, as the gate writes it: "gate: check testwaits 3s". The
// line is matched whole, so a stray word after the seconds is not read.
var gateCheckRE = regexp.MustCompile(`^gate: check ([A-Za-z0-9_-]+) ([0-9]+)s$`)

// gateMakeErrorRE reads the target off make's closing error line: "make: *** [Makefile:328: lint] Error 1".
// The line is matched whole, so a line that does not name a Makefile target is not read.
var gateMakeErrorRE = regexp.MustCompile(`^make(?:\[[0-9]+\])?: \*\*\* \[Makefile:[0-9]+: ([A-Za-z0-9_.-]+)\] Error [0-9]+$`)

// gateFailedStageRE reads the stage off "gate: FAILED at <stage>", without its parenthetical
// detail or "after Ns wall" tail.
var gateFailedStageRE = regexp.MustCompile(`^gate: FAILED at (.+?)(?: \(.*)?(?: after [0-9]+s wall)?$`)

// vetWallRE reads the integration vet's summary line, as internal/testpolicy/cmd/integrationvet
// writes it: "integration vet: 79 packages in 2 modules type-check with -tags integration in
// 1m5.8s". The package and module counts are not kept. The line is matched whole, so the vet's
// failure and error lines, which share the prefix, are not read as a wall.
var vetWallRE = regexp.MustCompile(`^integration vet: \d+ packages in \d+ modules type-check with -tags integration in (\S+)$`)

// The print-only check lines, each anchored at the start and matched up to the text the gate prints.
var (
	gateRedBasePassingRE  = regexp.MustCompile(`^redbase: \d+ new or changed test\(s\) in \d+ package\(s\), (\d+) passing without the change`)
	gateRedBaseNoResultRE = regexp.MustCompile(`^redbase: (\d+) of \d+ red test\(s\) had no result on base:`)
	gateErrBranchRE       = regexp.MustCompile(`^errbranch: would judge (\d+) added return call\(\.\.\.\) site\(s\), (\d+) not driven \(print only\)`)
)

// gateSeriesPrefix marks a tierwall series line printed into the job log for a CI gate, which has
// no series file: "tierwall-series: <json>".
const gateSeriesPrefix = "tierwall-series: "

// gateSeriesLine is the part of a series line the record reads: a package wall line carries pkg
// and no test, and cached marks a package go test served from its result cache.
type gateSeriesLine struct {
	Pkg    string   `json:"pkg"`
	Test   string   `json:"test"`
	Cached bool     `json:"cached"`
	Load1  *float64 `json:"load1"`
}

// ParseGateRunLog reads a gate job log into a GateRun. Setup runs from the runner's task line
// ("Runner <id> ... received task <n> ...") to the first lint line when that line comes before
// the build line or there is no build line, and to the build line otherwise; build runs to the
// unit tier line. LintS is the seconds of a "gate: check lint <seconds>s" line when present, else
// the span from the first lint line to the build line. The verdict line gives the unit wall,
// passed and FailedCheck. The
// integration vet's summary line gives its wall in seconds as VetS, and each "gate: check <name>
// <seconds>s" line adds one check's seconds to Checks. The tierwall report gives the tier, the
// gateRunPackagesKept slowest packages with a count of the rest, the first gateRunSlowTestsMax
// slow tests with a count of the rest, CPUs and pole; a "(cached)" ok line and a tierwall series
// line marked cached each count one cached package; the first series line with a load1 at or
// above zero sets Load1. A missing marker, or a stage that does not
// run forward, leaves its field zero, a tierwall line, a vet duration, a check line or a series
// line it cannot read is skipped rather than read as a value, and a line without a leading
// RFC3339 timestamp is skipped. Each text field it copies is cut to gateRunTextMax bytes on a
// rune boundary. The first redbase summary line sets RedBasePassing, the first no-result line
// RedBaseNoResult, and the first errbranch would-judge line ReturnCallSites and
// ReturnCallNotDriven; a count that does not fit an int leaves nil.
func ParseGateRunLog(log string) GateRun {
	var run GateRun
	var task, lint, build, unit time.Time
	var rbPass, rbNoRes, ebSeen bool
	var tw gateTierwall
	for _, line := range strings.Split(log, "\n") {
		at, msg, ok := splitGateLine(line)
		if !ok {
			continue
		}
		if f := strings.Fields(msg); len(f) == 3 && f[0] == "ok" && f[2] == "(cached)" {
			run.CachedPkgs++
		}
		switch {
		case task.IsZero() && strings.HasPrefix(msg, "Runner ") && strings.Contains(msg, " received task "):
			task = at
		case lint.IsZero() && strings.HasPrefix(msg, "lint:"):
			lint = at
		case build.IsZero() && strings.HasPrefix(msg, "gate: build"):
			build = at
		case unit.IsZero() && strings.HasPrefix(msg, "gate: unit tier"):
			unit = at
		case strings.HasPrefix(msg, "gate: PASSED in "), strings.HasPrefix(msg, "gate: FAILED at "):
			run.Passed = strings.HasPrefix(msg, "gate: PASSED in ")
			// A FAILED line is authoritative and names the failed check.
			if m := gateFailedStageRE.FindStringSubmatch(strings.TrimSuffix(msg, "\r")); !run.Passed && m != nil {
				run.FailedCheck = gateRunText(m[1])
			}
			// A wall too large for a float64 is left zero; the verdict still counts.
			if m := gateWallRE.FindStringSubmatch(msg); m != nil {
				if wall, err := strconv.ParseFloat(m[1], 64); err == nil {
					run.UnitWallS = wall
				}
			}
		case run.FailedCheck == "" && strings.HasPrefix(msg, "make"):
			// A lint failure prints no FAILED line: its make Error line names the target.
			if m := gateMakeErrorRE.FindStringSubmatch(strings.TrimSuffix(msg, "\r")); m != nil {
				run.FailedCheck = gateRunText(m[1])
			}
		case strings.HasPrefix(msg, "integration vet: "):
			// A duration that does not parse, or a negative one, is no wall: leave VetS zero.
			if m := vetWallRE.FindStringSubmatch(strings.TrimSuffix(msg, "\r")); m != nil {
				if d, err := time.ParseDuration(m[1]); err == nil && d > 0 {
					run.VetS = d.Seconds()
				}
			}
		case strings.HasPrefix(msg, "gate: check "):
			// A line that does not match whole, a seconds field too large for a float64 and a
			// name past gateRunChecksKept add nothing; the first line for a name wins.
			m := gateCheckRE.FindStringSubmatch(strings.TrimSuffix(msg, "\r"))
			if m == nil {
				continue
			}
			name := gateRunText(m[1])
			s, err := strconv.ParseFloat(m[2], 64)
			if _, seen := run.Checks[name]; seen || err != nil || len(run.Checks) >= gateRunChecksKept {
				continue
			}
			if run.Checks == nil {
				run.Checks = make(map[string]float64)
			}
			run.Checks[name] = s
		case strings.HasPrefix(msg, "redbase: "):
			if m := gateRedBasePassingRE.FindStringSubmatch(msg); m != nil && !rbPass {
				rbPass, run.RedBasePassing = true, gateCount(m[1])
			}
			if m := gateRedBaseNoResultRE.FindStringSubmatch(msg); m != nil && !rbNoRes {
				rbNoRes, run.RedBaseNoResult = true, gateCount(m[1])
			}
		case !ebSeen && strings.HasPrefix(msg, "errbranch: "):
			if m := gateErrBranchRE.FindStringSubmatch(msg); m != nil {
				ebSeen = true
				if sites, notDriven := gateCount(m[1]), gateCount(m[2]); sites != nil && notDriven != nil {
					run.ReturnCallSites, run.ReturnCallNotDriven = sites, notDriven
				}
			}
		case strings.HasPrefix(msg, "tierwall: "):
			tw.parse(&run, strings.TrimSuffix(strings.TrimPrefix(msg, "tierwall: "), "\r"))
		case strings.HasPrefix(msg, gateSeriesPrefix):
			// A line that is not JSON, or a test's timing line, adds nothing: only a package
			// line with pkg set and no test says a package's cache was hit.
			var line gateSeriesLine
			body := strings.TrimSuffix(strings.TrimPrefix(msg, gateSeriesPrefix), "\r")
			err := json.Unmarshal([]byte(body), &line)
			if err == nil && line.Cached && line.Pkg != "" && line.Test == "" {
				run.CachedPkgs++
			}
			if err == nil && run.Load1 == nil && line.Load1 != nil && *line.Load1 >= 0 {
				run.Load1 = line.Load1
			}
		}
	}
	setupEnd := build
	if !lint.IsZero() && (build.IsZero() || lint.Before(build)) {
		setupEnd = lint
	}
	run.SetupS = stageSeconds(task, setupEnd)
	run.LintS = stageSeconds(lint, build)
	if s, ok := run.Checks["lint"]; ok {
		run.LintS = s
	}
	run.BuildS = stageSeconds(build, unit)
	run.PolePkg, run.PoleS = gatePole(run.Packages)
	run.PackageCount = len(run.Packages)
	run.Packages = slowestPackages(run.Packages)
	run.Cgroup = gateRunText(run.Cgroup)
	run.PolePkg = gateRunText(run.PolePkg)
	for i := range run.Packages {
		run.Packages[i].Pkg = gateRunText(run.Packages[i].Pkg)
	}
	for i := range run.SlowTests {
		run.SlowTests[i].Pkg = gateRunText(run.SlowTests[i].Pkg)
		run.SlowTests[i].Test = gateRunText(run.SlowTests[i].Test)
	}
	return run
}

// tierwall line shapes, as internal/testpolicy/cmd/tierwall writes them. Each is matched whole, so
// a line that does not parse as one is not half-read as another.
var (
	tierwallTierRE = regexp.MustCompile(`^tier (\d+(?:\.\d+)?)s bar (\d+(?:\.\d+)?)s (OK|OVER)$`)
	tierwallCPURe  = regexp.MustCompile(`^cpus: NumCPU=(\d+) GOMAXPROCS=(\d+) cgroup=(.+)$`)
	tierwallPkgRE  = regexp.MustCompile(`^(\S+) (\d+(?:\.\d+)?)s$`)
	tierwallSlowRE = regexp.MustCompile(`^  (\S+) (\S+) (\d+(?:\.\d+)?)s$`)
)

// gateTierwall is the state kept while reading the tierwall report: whether the slow-tests block
// is open, so a test-shaped line outside it is not read as one.
type gateTierwall struct{ slow bool }

// parse reads one line of the tierwall report, msg being the text after "tierwall: ".
func (w *gateTierwall) parse(run *GateRun, msg string) {
	if msg == "slow tests" {
		w.slow = true
		return
	}
	if w.slow {
		if m := tierwallSlowRE.FindStringSubmatch(msg); m != nil {
			if s, ok := gateSecs(m[3]); ok {
				if len(run.SlowTests) >= gateRunSlowTestsMax {
					run.SlowTestsDropped++
				} else {
					run.SlowTests = append(run.SlowTests, GateRunTest{Pkg: m[1], Test: m[2], S: s})
				}
			}
			return
		}
		w.slow = false
	}
	if m := tierwallTierRE.FindStringSubmatch(msg); m != nil {
		s, sok := gateSecs(m[1])
		bar, bok := gateSecs(m[2])
		if sok && bok {
			run.TierS, run.TierBarS, run.Over = s, bar, m[3] == "OVER"
		}
		return
	}
	if m := tierwallCPURe.FindStringSubmatch(msg); m != nil {
		ncpu, err := strconv.Atoi(m[1])
		procs, perr := strconv.Atoi(m[2])
		if err == nil && perr == nil {
			run.NumCPU, run.GOMAXPROCS, run.Cgroup = ncpu, procs, strings.TrimSpace(m[3])
		}
		return
	}
	if m := tierwallPkgRE.FindStringSubmatch(msg); m != nil {
		if s, ok := gateSecs(m[2]); ok {
			run.Packages = append(run.Packages, GateRunPackage{Pkg: m[1], S: s})
		}
	}
}

// gateSecs reads a tierwall seconds field such as "29.3s"; ok is false when it is too large for a
// float64.
func gateSecs(field string) (float64, bool) {
	v, err := strconv.ParseFloat(strings.TrimSuffix(field, "s"), 64)
	return v, err == nil
}

// slowestPackages is the gateRunPackagesKept slowest of pkgs, slowest first, equal seconds in
// the order given. A list at or under the limit is kept whole in that order of seconds too.
func slowestPackages(pkgs []GateRunPackage) []GateRunPackage {
	if len(pkgs) == 0 {
		return pkgs
	}
	sorted := slices.Clone(pkgs)
	slices.SortStableFunc(sorted, func(a, b GateRunPackage) int { return cmp.Compare(b.S, a.S) })
	return sorted[:min(len(sorted), gateRunPackagesKept)]
}

// gatePole is the longest package, the first of equals; empty when the report listed none.
func gatePole(pkgs []GateRunPackage) (string, float64) {
	name, s := "", 0.0
	for i, p := range pkgs {
		if i == 0 || p.S > s {
			name, s = p.Pkg, p.S
		}
	}
	return name, s
}

// gateCount parses a count field; nil when it does not fit an int.
func gateCount(field string) *int {
	if v, err := strconv.Atoi(field); err == nil {
		return &v
	}
	return nil
}

// splitGateLine splits a line into its RFC3339 timestamp and the text after it; ok is false when
// the line has no text or its first field is not a timestamp.
func splitGateLine(line string) (at time.Time, msg string, ok bool) {
	stamp, msg, found := strings.Cut(line, " ")
	at, err := time.Parse(time.RFC3339, stamp)
	return at, msg, found && err == nil
}

// stageSeconds is the seconds from a stage's start to its end: zero when either marker is missing
// or the end is before the start.
func stageSeconds(from, to time.Time) float64 {
	if from.IsZero() || to.IsZero() || to.Before(from) {
		return 0
	}
	return to.Sub(from).Seconds()
}
