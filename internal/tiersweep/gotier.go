package tiersweep

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Exec runs argv in dir with env (nil inherits the process's environment) and
// sends its stdout and stderr to out. It returns the exit code, where 0 passes.
type Exec func(dir string, env []string, argv []string, out io.Writer) int

// ProcessExec is the production Exec. A command that does not start returns
// 127, the shell's code for a command not found, so the package counts as
// failed rather than passed.
var ProcessExec Exec = func(dir string, env []string, argv []string, out io.Writer) int {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = out
	cmd.Stderr = out
	err := cmd.Run()
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	fmt.Fprintf(out, "%s: %v\n", argv[0], err)
	return 127
}

// excerptLines is how many matching lines a failed package shows on stderr:
// enough to name the failure, few enough that a red tier stays readable.
const excerptLines = 5

// SlowTest is the shortest test a -json run writes to timings.jsonl: below it a
// test is noise beside the package's wall, and a per-test cap is slowcheck's
// job, not the sweep's (gt-juo5e). tierwall lists the same tests in the gate
// log (gt-vijwck), so both read this one threshold.
const SlowTest = 5 * time.Second

// SlowTests returns the tests that took SlowTest or longer, in stream order.
func SlowTests(tests []TestTime) []TestTime {
	var slow []TestTime
	for _, tt := range tests {
		if tt.Elapsed >= SlowTest.Seconds() {
			slow = append(slow, tt)
		}
	}
	return slow
}

// Runner runs one tier's packages, one at a time unless Jobs names more, so no
// single go test outlives its timeout and a red package is named on its own.
type Runner struct {
	// Exec runs each package's command. ProcessExec in production.
	Exec Exec
	// CreateLog opens one package's log file. os.Create in production; a test
	// injects a writer whose write fails, the way a full disk does.
	CreateLog func(path string) (io.WriteCloser, error)
	// LogDir holds one log per package, named by tier and package.
	LogDir string
	// Timeout is the per-package go test timeout, as go test takes it.
	Timeout string
	// SkipList is TIER_SWEEP_SKIP, read by SkipFor.
	SkipList string
	// Label, when not empty, is appended as "~label" to each package's name, so
	// two runs of one package keep their own log and resume key. The skip list
	// names the labeled entry; a record for the unlabeled name is not matched.
	Label string
	// Env is the environment each package's command runs in. Nil inherits the
	// process's environment.
	Env []string
	// Stderr receives the progress lines and the failure excerpts.
	Stderr io.Writer
	// Timings receives the run's timing lines in the order they finish; nil writes none.
	Timings *Timings
	// Now is the clock a package's wall time is read from. Nil means time.Now.
	Now func() time.Time
	// Sample reads the container's cgroup counters around each package's command.
	// Nil, or a read that fails, leaves the package's timing line without a
	// cgroup key; neither changes whether the package passed.
	Sample func() (CgroupSample, error)
	// Peak, when not nil, starts sampling the container's memory for one
	// package's command and returns stop, which ends the sampling and reports
	// the largest reading in bytes. Nil, or a stop that fails, leaves the line's
	// mem_peak_bytes key out and changes no verdict; the failure is named on
	// Stderr once per run, as a failed Sample is. With more than one job the
	// value covers the whole container, since the jobs share it.
	Peak func() (stop func() (int64, error))
	// Jobs is how many packages run at once. Zero or one runs them one at a
	// time in list order; more runs them on that many workers (gt-0rtgc).
	Jobs int
	// Pooled starts every package on the pool, serial.txt packages included, so
	// a tier that can run them beside others runs nothing alone (gt-edl2yv); a
	// run of one job already starts every package one at a time.
	Pooled bool
	// Walls is the previous run's wall time per tier and package, keyed by
	// TimingsKey. A run of more than one job starts the longest packages first;
	// nil, or a package with no entry, keeps list order. A run of one job
	// ignores Walls and keeps list order, so it prints what it always has.
	Walls map[string]int64
	// Began, when not nil, is told each package the pool is about to hand to
	// Exec, before the pool starts the next one. The pool cannot see a command's
	// own start, so a test reads the order the pool hands them out from here.
	Began func(pkg string)
	// Resume, when not nil, is the record of the packages already passed at this
	// commit and skip list: a package it names counts as passed and is not run,
	// and each package that passes is appended to it (gt-loqew).
	Resume *Resume
	// JSON makes each package's command print go test's -json stream: the log
	// holds the plain text the same run would print, and every top-level test
	// that took SlowTest or longer is written to Timings as a test line
	// (gt-juo5e). False keeps the command's own output as it comes.
	JSON bool
	// Stream, when not nil, makes the pipe a -json command writes into, as
	// io.Pipe does by default. A test injects a stream whose read fails, the way
	// a capture that breaks does (gt-juo5e).
	Stream func() (io.ReadCloser, io.WriteCloser)
	// Shards is the package names (as printed) that run as K shards of one test
	// binary, from shard.txt (gt-rw118). A package with no entry runs as one
	// go test, as it always has.
	Shards map[string]int
	// TestWalls is the previous run's wall time per listed test, in seconds,
	// keyed by TestWallKey. A shard partition reads it; nil partitions by count.
	TestWalls map[string]float64
	// cgroup is the run's one cgroup sampling note: the first failure to read the
	// counters is named on Stderr, and later ones are silent. Shared by every
	// package, so the note is spent once per run (gt-3wb27k).
	cgroup cgroupNote
	// stderr keeps the progress lines and the reports whole while a run of more
	// than one job writes them from the dispatcher and the collector at once.
	stderrMu sync.Mutex
	// skipped is every skip noteSkipped saw as its package, test and reason,
	// appended under stderrMu and read by SkippedTests and SkipLines.
	skipped []skippedTest
}

// skippedTest is one skip a run saw: its package, test and reason.
type skippedTest struct {
	pkg, test, reason string
}

// Counts is one tier's tally: the packages that passed, failed and were
// skipped, and the names of the ones that failed.
type Counts struct {
	Passed, Failed, Skipped int
	FailedNames             []string
}

// Tier runs go test for each package in pkgs, in dir, under prefix and before
// args, and tallies the results. A package's name is the one the skip list and
// the log use, so a failure in a nested module reads ./tracker/store/pgtest.
// The counts and the failed names follow pkgs' order whatever order the
// packages ran in; a run with Jobs of one or less prints each package's line
// where the package is listed, as the sweep always has.
func (r *Runner) Tier(tier, dir string, prefix, args, pkgs []string) Counts {
	return r.TierJSON(r.JSON, tier, dir, prefix, args, pkgs)
}

// TierJSON is Tier with the -json choice named by the call instead of read from
// r.JSON, so one Runner runs a tier with the stream and the next without it and
// no caller toggles the shared field (gt-juo5e).
func (r *Runner) TierJSON(json bool, tier, dir string, prefix, args, pkgs []string) Counts {
	tasks := r.tasks(tier, dir, pkgs, r.passed())
	for _, t := range tasks {
		t.json = json
	}
	r.runTasks(tier, dir, prefix, args, tasks)
	return tally(tasks)
}

// passed is the set of packages this tier may count without running them. The
// record is read once, as the tier starts, so packages this run appends cannot
// make a later read think they were passed by an earlier run.
func (r *Runner) passed() map[string]bool {
	if r.Resume == nil {
		return nil
	}
	return r.Resume.Passed()
}

// task is one package's place in a tier run: the package, the name the skip
// list and the log use, the -skip pattern, and what running it produced. Tasks
// keep the caller's list order, which is the order the counts are taken in.
type task struct {
	pkg     string
	name    string
	pattern string
	skip    bool
	resume  bool
	refuse  bool
	// json is whether the package's command prints the -json stream: set by the
	// tier's call (Runner.TierJSON).
	json   bool
	result packageResult
	// group is set on a package that runs as shards: it holds the shards and
	// the package's verdict (shardrun.go). Nil for a package run as one command.
	group *shardGroup
	// shard is set on one shard of a group: its place and its command.
	shard *shardPart
	// cwd and argv are a shard's directory and command, built by the group.
	cwd  string
	argv []string
	// text is a shard's plain output, which the group merges into the log.
	text string
}

// label is the task's name as a progress line shows it: a shard names its place.
func (t *task) label() string {
	if t.shard == nil {
		return t.name
	}
	return fmt.Sprintf("%s shard %d/%d", t.name, t.shard.index, t.shard.of)
}

// packageResult is what one package's command left behind: the log, the exit
// code, the clock reading before it started, the failures to report, and the
// tests a -json stream ended.
type packageResult struct {
	ran       bool
	code      int
	start     time.Time
	log       string
	createErr error
	closeErr  error
	// logErr is a failure to read the -json stream or to write its plain text to
	// the log. Like a close, it leaves the package not passed: its log cannot be
	// read, so nothing vouches for what ran.
	logErr error
	// tests are the top-level tests the stream ended, for the slow-test lines.
	tests []TestTime
	// cgroup is what the container spent while the package ran, when the run
	// could read it; nil leaves the key off the package's timing line.
	cgroup *CgroupSample
	// cgroupErr is a failure to read the counters around the command. It leaves
	// cgroup nil and never changes whether the package passed.
	cgroupErr error
	// memPeak is the largest memory reading the container reached while the
	// command ran, in bytes; memPeakErr a failure of that read, which leaves the
	// key off the line and never changes whether the package passed.
	memPeak    int64
	memPeakErr error
}

// tasks resolves each package's fate before anything runs. A skipped package
// stays skipped rather than resumed: the skip list is the operator's decision to
// run nothing there, and counting it as passed would report a tier that ran.
func (r *Runner) tasks(tier, dir string, pkgs []string, passed map[string]bool) []*task {
	tasks := make([]*task, 0, len(pkgs))
	for _, pkg := range pkgs {
		t := &task{pkg: pkg, name: packageName(dir, pkg)}
		if r.Label != "" {
			t.name += "~" + r.Label
		}
		switch whole, pattern := SkipFor(r.SkipList, tier, t.name); {
		case strings.HasPrefix(pkg, "-"):
			t.refuse = true
		case whole:
			t.skip = true
		case passed[TimingsKey(tier, t.name)]:
			t.resume = true
		default:
			t.pattern = pattern
			// A package with a partial skip runs whole: its -skip pattern is go
			// test's to apply, and a shard could not tell a skipped test from one
			// that never ran (gt-rw118).
			if pattern == "" && r.Shards[t.name] > 0 {
				t.group = &shardGroup{k: r.Shards[t.name]}
			}
		}
		tasks = append(tasks, t)
	}
	return tasks
}

// runTasks prints each package's line and runs the ones with a command to run,
// one at a time in list order when Jobs is one, on a bounded pool in start
// order when it names more.
func (r *Runner) runTasks(tier, dir string, prefix, args []string, tasks []*task) {
	if r.jobs() <= 1 {
		// The serial run keeps the sweep's original lines byte for byte: a
		// package is announced, skipped or refused where it is listed, and the
		// previous run's walls never reorder it (gt-0rtgc).
		for _, t := range tasks {
			if !r.announce(tier, t) {
				continue
			}
			if t.group == nil {
				r.runOne(tier, dir, prefix, args, t)
				continue
			}
			r.prepareGroup(tier, dir, prefix, args, t)
			for _, c := range t.group.children {
				r.runOne(tier, dir, prefix, args, c)
			}
			r.finishGroup(tier, t)
		}
		return
	}
	var run, groups []*task
	for _, t := range tasks {
		if !r.announce(tier, t) {
			continue
		}
		if t.group == nil {
			run = append(run, t)
			continue
		}
		// A sharded package is built and listed before the pool starts, so its
		// shards join the pool like any package and its verdict follows them.
		r.prepareGroup(tier, dir, prefix, args, t)
		groups = append(groups, t)
		run = append(run, t.group.children...)
	}
	// A serial package runs after the pool has drained, so nothing of another
	// package runs beside it (gt-0rtgc).
	// A Pooled run starts it on the pool too (gt-edl2yv).
	ordered := startOrder(run, r.Walls, tier)
	parallel, serial := splitSerial(ordered)
	if r.Pooled {
		parallel, serial = ordered, nil
	}
	r.pool(tier, dir, prefix, args, parallel)
	// A run-alone package's shards run beside each other: a unit of shards takes
	// the pool, and a unit of one still runs alone (gt-0kestr).
	for _, unit := range serialUnits(serial) {
		if len(unit) == 1 {
			r.runOne(tier, dir, prefix, args, unit[0])
			continue
		}
		r.pool(tier, dir, prefix, args, unit)
	}
	for _, g := range groups {
		r.finishGroup(tier, g)
	}
}

// announce prints the line a package earns before it runs and reports whether
// it has a command to run: a refused or skipped package prints its line and
// runs nothing.
func (r *Runner) announce(tier string, t *task) bool {
	switch {
	case t.refuse:
		// go test would read it as a flag, so it fails closed and never runs.
		fmt.Fprintf(r.Stderr, "%s: package argument starts with a dash\n", t.name)
	case t.skip:
		fmt.Fprintf(r.Stderr, "%s: %s %s SKIPPED (%s)\n", Name, tier, t.name, EnvSkip)
	case t.resume:
		fmt.Fprintf(r.Stderr, "%s: %s %s RESUMED (%s)\n", Name, tier, t.name, EnvResume)
	default:
		return true
	}
	return false
}

// jobs is how many packages may run at once; the zero value runs one.
func (r *Runner) jobs() int {
	if r.Jobs < 1 {
		return 1
	}
	return r.Jobs
}

// runOne runs one package in this goroutine and reports it.
func (r *Runner) runOne(tier, dir string, prefix, args []string, t *task) {
	r.start(tier, t)
	t.result = r.runPackage(tier, dir, prefix, args, t, nil)
	r.report(tier, t)
}

// start prints the progress line a package's command is announced with.
func (r *Runner) start(tier string, t *task) {
	r.stderrMu.Lock()
	defer r.stderrMu.Unlock()
	fmt.Fprintf(r.Stderr, "%s: %s %s ...\n", Name, tier, t.label())
}

// runPackage creates one package's log, runs its command and closes the log.
// begin, when not nil, reports that the command has begun; a pool hands the
// next package out only once it has heard that, so commands start in plan
// order. A package whose log cannot be created calls it too, so the pool is
// never left waiting on a command that never runs.
func (r *Runner) runPackage(tier, dir string, prefix, args []string, t *task, begin func()) packageResult {
	// A shard is one command of a sharded package, run in its own directory, and
	// its command is built by the group (gt-rw118).
	if t.shard != nil {
		return r.runShard(t, begin)
	}
	began := false
	beganOnce := func() {
		if !began {
			began = true
			if begin != nil {
				begin()
			}
		}
	}
	defer beganOnce()
	log := filepath.Join(r.LogDir, LogName(tier, t.name))
	f, err := r.createLog(log)
	if err != nil {
		// Without a log the package cannot be run, and it is not passed.
		beganOnce()
		return packageResult{log: log, createErr: err}
	}
	argv := append(append([]string{}, prefix...), "go", "test", "-count=1", "-timeout", r.Timeout)
	if t.json {
		argv = append(argv, "-json")
	}
	argv = append(argv, args...)
	if t.pattern != "" {
		argv = append(argv, "-skip", t.pattern)
	}
	argv = append(argv, t.pkg)
	start := r.now()
	stopPeak := func() (int64, error) { return 0, nil }
	if r.Peak != nil {
		stopPeak = r.Peak()
	}
	end := measureCgroup(r.Sample)
	beganOnce()
	code, tests, logErr := r.execLogged(t.json, dir, argv, f)
	memPeak, memPeakErr := stopPeak()
	if memPeakErr != nil {
		memPeak = 0
	}
	closeErr := f.Close()
	cgroup, cgroupErr := end()
	return packageResult{ran: true, code: code, start: start, log: log, closeErr: closeErr, logErr: logErr, tests: tests, cgroup: cgroup, cgroupErr: cgroupErr, memPeak: memPeak, memPeakErr: memPeakErr}
}

// createLog opens one package's log: the injected seam when a test names one, a
// new file at path otherwise.
func (r *Runner) createLog(path string) (io.WriteCloser, error) {
	if r.CreateLog != nil {
		return r.CreateLog(path)
	}
	return os.Create(path)
}

// execLogged runs one package's command with its output going to w. A run
// without JSON writes the command's output there as it comes. A -json run writes
// the plain text the same run would print, and returns the stream's terminal
// events for the slow-test lines. A stream that cannot be read or captured
// leaves the command's exit code alone and returns that error, so the caller can
// fail a package whose log does not vouch for what ran (gt-juo5e).
func (r *Runner) execLogged(json bool, dir string, argv []string, w io.Writer) (int, []TestTime, error) {
	if !json {
		return r.Exec(dir, r.Env, argv, w), nil, nil
	}
	return r.execJSON(dir, argv, w)
}

// execJSON runs one command whose output is a go test -json stream (or a test
// binary run with -test.v=test2json): w gets the plain text the stream carries,
// and the terminal events of its top-level tests come back. A shard always reads
// its stream this way, whatever JSON the runner is set to (gt-rw118).
func (r *Runner) execJSON(dir string, argv []string, w io.Writer) (int, []TestTime, error) {
	pr, pw := r.pipe()
	type parsed struct {
		tests []TestTime
		err   error
	}
	done := make(chan parsed, 1)
	go func() {
		text, tests, err := ParseTestJSON(pr)
		if err == nil {
			_, err = io.WriteString(w, text)
		}
		if err != nil {
			err = fmt.Errorf("capture -json output: %w", err)
			// Nothing reads the rest of the stream now, so the command's writes
			// must fail rather than block on the pipe.
			_ = pr.Close()
		}
		done <- parsed{tests: tests, err: err}
	}()
	code := r.Exec(dir, r.Env, argv, pw)
	// The command is done, so the stream ends here whatever it wrote. A
	// PipeWriter's Close returns nil: the read half carries any failure.
	_ = pw.Close()
	p := <-done
	if p.err != nil {
		return code, p.tests, p.err
	}
	return code, p.tests, nil
}

// pipe is the stream a -json command writes into: the injected one when a test
// names one, an io.Pipe otherwise.
func (r *Runner) pipe() (io.ReadCloser, io.WriteCloser) {
	if r.Stream != nil {
		return r.Stream()
	}
	pr, pw := io.Pipe()
	return pr, pw
}

// report writes the failure a package's result names and records its timing.
func (r *Runner) report(tier string, t *task) {
	r.stderrMu.Lock()
	defer r.stderrMu.Unlock()
	if t.shard != nil {
		r.reportShard(tier, t)
		return
	}
	res := t.result
	if res.createErr != nil {
		fmt.Fprintf(r.Stderr, "    create log %s: %v\n", res.log, res.createErr)
		return
	}
	r.addTiming(tier, t.name, res)
	r.addSlowTests(tier, t.name, res.tests)
	r.noteSkipped(tier, t.name, res.tests)
	r.cgroup.report(r.Stderr, res.cgroupErr)
	r.cgroup.report(r.Stderr, res.memPeakErr)
	r.reportLog(tier, t)
}

// reportLog records a package that passed and writes the log's problems and its
// failure excerpt. The caller holds stderrMu.
func (r *Runner) reportLog(tier string, t *task) {
	res := t.result
	if res.passed() {
		r.recordPass(tier, t.name)
	}
	if res.closeErr != nil {
		fmt.Fprintf(r.Stderr, "    close log %s: %v\n", res.log, res.closeErr)
	}
	if res.logErr != nil {
		fmt.Fprintf(r.Stderr, "    log %s: %v\n", res.log, res.logErr)
	}
	if res.code != 0 || res.closeErr != nil || res.logErr != nil {
		if err := r.excerpt(res.log); err != nil {
			fmt.Fprintf(r.Stderr, "    read log %s: %v\n", res.log, err)
		}
	}
}

// passed reports whether a package's result is one the tier counts as passed:
// its command ran, its log was opened, written and closed, and it exited zero.
func (res packageResult) passed() bool {
	return res.ran && res.createErr == nil && res.code == 0 && res.closeErr == nil && res.logErr == nil
}

// tally counts the run in the caller's package-list order, so a failure is
// named where the package was listed whatever order it ran in.
func tally(tasks []*task) Counts {
	var c Counts
	for _, t := range tasks {
		switch {
		case t.refuse:
			c.Failed++
			c.FailedNames = append(c.FailedNames, t.name)
		case t.skip:
			c.Skipped++
		case t.resume, t.result.passed():
			c.Passed++
		default:
			c.Failed++
			c.FailedNames = append(c.FailedNames, t.name)
		}
	}
	return c
}

// recordPass appends a package that passed to the resume record, so a sweep a
// restart cuts after it does not run it again (gt-loqew).
func (r *Runner) recordPass(tier, name string) {
	if r.Resume == nil {
		return
	}
	r.Resume.Record(tier, name)
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// addTiming records one started package's line in the run's timings.
func (r *Runner) addTiming(tier, name string, res packageResult) {
	if r.Timings == nil {
		return
	}
	r.Timings.Add(Timing{
		Tier:         tier,
		Package:      name,
		WallMS:       r.now().Sub(res.start).Milliseconds(),
		TestMS:       r.testElapsed(res.log),
		Exit:         res.code,
		Start:        res.start.Format(time.RFC3339Nano),
		Cgroup:       res.cgroup,
		MemPeakBytes: res.memPeak,
	})
}

// testElapsed is the time go test's last `ok` or `FAIL` line in log says the
// test binary ran, in milliseconds; 0 leaves test_ms out when the log cannot be
// read (named on stderr once) or names no such line. The caller holds stderrMu.
func (r *Runner) testElapsed(log string) int64 {
	data, err := os.ReadFile(log)
	if err != nil {
		fmt.Fprintf(r.Stderr, "    read log %s: %v\n", log, err)
		return 0
	}
	var ms int64
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Split(line, "\t")
		verdict := strings.TrimSpace(fields[0])
		if len(fields) < 3 || (verdict != "ok" && verdict != "FAIL") {
			continue
		}
		if sec, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(fields[2]), "s"), 64); err == nil {
			ms = int64(sec*1000 + 0.5)
		}
	}
	return ms
}

// addSlowTests writes one test line per top-level test that took SlowTest or
// longer, so the next sweep can name the tests inside a slow package
// (gt-juo5e). A test's time is recorded even when the package failed: the test
// that took the minutes is the one to look at. Only integration records them.
func (r *Runner) addSlowTests(tier, name string, tests []TestTime) {
	if r.Timings == nil || tier != TierIntegration {
		return
	}
	for _, tt := range SlowTests(tests) {
		r.Timings.AddTest(TestTimingOf(tier, name, tt))
	}
}

// noteSkipped writes one line naming a package's skipped top-level tests, sorted,
// the first five and a count of the rest (gt-q2wk7h), and keeps every skip it
// saw, subtests included, with its reason. A skip is not a failure: the counts
// and the verdict stay as they are. The caller holds stderrMu.
func (r *Runner) noteSkipped(tier, name string, tests []TestTime) {
	var skipped []string
	for _, tt := range tests {
		for _, sk := range tt.Skips {
			r.skipped = append(r.skipped, skippedTest{pkg: name, test: sk.Test, reason: sk.Reason})
			if tt.Action == "skip" && sk.Test == tt.Test {
				skipped = append(skipped, sk.Test)
			}
		}
	}
	if len(skipped) == 0 {
		return
	}
	sort.Strings(skipped)
	named := strings.Join(skipped[:min(len(skipped), 5)], ", ")
	if more := len(skipped) - 5; more > 0 {
		named += fmt.Sprintf(", and %d more", more)
	}
	fmt.Fprintf(r.Stderr, "%s: %s %s: %d test(s) skipped: %s\n", Name, tier, name, len(skipped), named)
}

// SkippedTests returns the skipped top-level tests noteSkipped found, each as
// "<package> <test>", sorted. It takes stderrMu, the lock noteSkipped runs under.
func (r *Runner) SkippedTests() []string {
	r.stderrMu.Lock()
	defer r.stderrMu.Unlock()
	var skipped []string
	for _, sk := range r.skipped {
		if !strings.Contains(sk.test, "/") {
			skipped = append(skipped, sk.pkg+" "+sk.test)
		}
	}
	sort.Strings(skipped)
	return skipped
}

// SkipLines returns a tier's closing skip report: one line per reason, the most
// frequent first with ties by reason, ten tests named per reason and twenty
// reasons listed, then a count of the rest; with no skip, one line saying so.
// Packages taken from the resume record are not run, so their skips are not
// listed. It takes stderrMu, the lock noteSkipped runs under.
func (r *Runner) SkipLines(tier string) []string {
	r.stderrMu.Lock()
	skips := append([]skippedTest(nil), r.skipped...)
	r.stderrMu.Unlock()
	if len(skips) == 0 {
		return []string{fmt.Sprintf("%s: %s: 0 test(s) skipped in all", Name, tier)}
	}
	byReason := map[string][]string{}
	for _, sk := range skips {
		byReason[sk.reason] = append(byReason[sk.reason], sk.pkg+" "+sk.test)
	}
	reasons := make([]string, 0, len(byReason))
	for reason := range byReason {
		reasons = append(reasons, reason)
	}
	sort.Slice(reasons, func(i, j int) bool {
		ci, cj := len(byReason[reasons[i]]), len(byReason[reasons[j]])
		if ci != cj {
			return ci > cj
		}
		return reasons[i] < reasons[j]
	})
	var lines []string
	for i, reason := range reasons {
		if i == 20 {
			lines = append(lines, fmt.Sprintf("%s: %s: %d more skip reason(s) not listed", Name, tier, len(reasons)-20))
			break
		}
		names := byReason[reason]
		sort.Strings(names)
		named := strings.Join(names[:min(len(names), 10)], ", ")
		if more := len(names) - 10; more > 0 {
			named += fmt.Sprintf(", and %d more", more)
		}
		lines = append(lines, fmt.Sprintf("%s: %s: skipped %q: %d test(s): %s", Name, tier, reason, len(names), named))
	}
	return lines
}

// TestTimingOf is the timings line of one slow test of a package in tier, the
// line the sweep and tierwall both write (gt-vijwck).
func TestTimingOf(tier, pkg string, tt TestTime) TestTiming {
	return TestTiming{
		Kind:      kindTest,
		Tier:      tier,
		Package:   pkg,
		Test:      tt.Test,
		ElapsedMS: int64(tt.Elapsed*1000 + 0.5),
	}
}

// excerpt writes the first excerptLines failure lines of a log to stderr,
// indented, so the red package's cause shows without opening the log. A log
// with no failure line shows its last excerptLines lines instead: a command
// that did not start leaves its reason there, not behind a failure marker.
func (r *Runner) excerpt(log string) error {
	data, err := os.ReadFile(log)
	if err != nil {
		return err
	}
	text := strings.TrimRight(string(data), "\n")
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	shown := 0
	for _, line := range lines {
		if shown == excerptLines {
			break
		}
		if isFailureLine(line) {
			fmt.Fprintf(r.Stderr, "    %s\n", line)
			shown++
		}
	}
	if shown == 0 {
		if len(lines) > excerptLines {
			lines = lines[len(lines)-excerptLines:]
		}
		for _, line := range lines {
			fmt.Fprintf(r.Stderr, "    %s\n", line)
		}
	}
	return nil
}

// isFailureLine reports whether a log line is one the excerpt shows.
func isFailureLine(line string) bool {
	return strings.HasPrefix(line, "--- FAIL") ||
		strings.HasPrefix(line, "panic:") ||
		strings.HasPrefix(line, "FAIL")
}

// packageName is the name a package reports as. Under dir "." it is the
// package as given; under a nested module's dir it is ./dir for the module
// root's ./ and ./dir/pkg for the rest.
func packageName(dir, pkg string) string {
	if dir == "." {
		return pkg
	}
	if pkg == "./" {
		return "./" + dir
	}
	return "./" + dir + "/" + strings.TrimPrefix(pkg, "./")
}

// LogName is the log file for one package: the tier, the package name without
// its leading ./ with each / read as _, then the first four bytes (eight hex
// characters) of the name's sha256. The hash keeps names that read alike, such
// as ./a/b_c and ./a_b/c, in separate files; the tier keeps a name that starts
// with a dash from starting the file name with one. The daemon reads a Go
// tier's failure log under this name (internal/daemon/tier_sweep_bead.go).
func LogName(tier, name string) string {
	sum := sha256.Sum256([]byte(name))
	readable := strings.ReplaceAll(strings.TrimPrefix(name, "./"), "/", "_")
	return fmt.Sprintf("%s-%s-%x.log", tier, readable, sum[:4])
}
