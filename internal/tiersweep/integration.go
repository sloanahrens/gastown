package tiersweep

import (
	"bytes"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"time"
)

// TierDocker is the untagged container run: the docker.txt packages, which the
// container trigger may skip. It is the tier name the trigger takes.
const TierDocker = "integration-docker"

const (
	// dockerList is the container package list, relative to the repository root.
	dockerList = "internal/testpolicy/docker.txt"
	// triggerPkg is the container trigger the sweep runs as a child process.
	triggerPkg = "./internal/tiertrigger/cmd/tiertrigger"
)

// taggedArgs are the go test arguments for the integration build.
var taggedArgs = []string{"-tags", "integration"}

// Sweep is one tier-sweep run's options and seams. Exec runs go, gt and git,
// Src reads the repository, and Now is the clock, so a tier runs under fakes
// with no toolchain.
type Sweep struct {
	// Opts are the run's resolved options.
	Opts Options
	// Exec runs every command. ProcessExec in production.
	Exec Exec
	// BuildExec runs the sweep's one go build under a wall-clock bound
	// (buildGT). ProcessBuildExec in production. Nil runs the build through
	// Exec, which takes no deadline.
	BuildExec BuildExec
	// CgoEnv returns the cgo entries the go build needs on top of the
	// environment it is handed (buildGT). Nil takes buildflags.ICUCgoEnv.
	CgoEnv func(base []string) []string
	// MkdirTemp makes the temporary directory a host sweep builds its gt
	// binary in (buildGT). Nil takes os.MkdirTemp.
	MkdirTemp func(dir, pattern string) (string, error)
	// RemoveAll deletes the directory the gt binary was built in, once the
	// integration tier's packages have run (buildGT). Nil takes os.RemoveAll.
	RemoveAll func(path string) error
	// Src lists and reads the repository's files, relative to the directory
	// it is asked from.
	Src Source
	// Environ is the environment the container trigger runs in. The sweep adds
	// its TIER_SWEEP_* values to it, so it must hold the whole process
	// environment, PATH included.
	Environ []string
	// Stderr receives the progress lines, the failure excerpts and the
	// trigger's own failure lines.
	Stderr io.Writer
	// Now is the clock a tier's elapsed time is read from, and the one each
	// package's wall time is read from.
	Now func() time.Time
	// Timings receives one line per package a tier runs, and holds the lines for
	// TIER_SWEEP_TIMINGS. Run sets it; nil writes no timings.
	Timings *Timings
	// Sample reads the container's cgroup counters around each package's
	// command, so its line records what the container spent while it ran. Run
	// sets it from the host's CgroupDir; nil samples nothing.
	Sample func() (CgroupSample, error)
	// Peak starts a watch on the container's memory around each package's
	// command, so a race line records the largest reading it reached. Run sets it
	// from the host's CgroupDir and Tick; nil watches nothing.
	Peak func() (stop func() (int64, error))
	// Walls is the previous run's wall time per tier and package, keyed by
	// TimingsKey. Run sets it from TIER_SWEEP_TIMINGS before the first package
	// starts; nil starts the packages in list order.
	Walls map[string]int64
	// Began is handed to each parallel Runner as its Began; nil records nothing.
	Began func(pkg string)
	// Resume is the run's record of the packages already passed at this commit
	// and skip list. Run sets it from TIER_SWEEP_RESUME; nil resumes nothing.
	Resume *Resume
	// Shards is the shard plan, from shard.txt: the packages the integration tier
	// runs as K shards. Nil runs every package whole.
	Shards map[string]int
	// ShardErr is the error reading the shard plan. The integration tier is RED
	// with no names when it is set: a plan that cannot be read runs nothing.
	ShardErr error
	// TestWalls is the previous run's wall per listed test, which a shard
	// partition balances by. Run sets it from TIER_SWEEP_TIMINGS; nil partitions
	// by count.
	TestWalls map[string]float64
}

// integrationPlan is what the integration tier runs.
type integrationPlan struct {
	// root is the root module's tagged packages, without the nested modules'.
	root []string
	// docker is the docker.txt packages, each as ./pkg.
	docker []string
	// modules holds each nested module's tagged packages, module-relative.
	modules []moduleRun
}

// moduleRun is one nested module's packages, run in the module's directory.
type moduleRun struct {
	dir  string
	pkgs []string
}

// Integration runs the integration tier and returns its summary line and
// whether it is RED. The root's tagged packages run first, then the container
// packages, then each nested module's tagged packages in its own directory.
// The names keep that order, so "untagged:" labels only the container group.
func (s *Sweep) Integration() (line string, red bool) {
	start := s.Now()
	elapsed := func() int { return int(s.Now().Sub(start) / time.Second) }
	if s.ShardErr != nil {
		// A shard plan that cannot be read runs nothing, so the tier fails closed,
		// as a list that cannot be read does below.
		fmt.Fprintf(s.Stderr, "%s: %s: shard plan: %v\n", Name, TierIntegration, s.ShardErr)
		return Summary(TierIntegration, s.Opts.LogDir, 0, 0, 0, "", elapsed())
	}
	tested := s.headCommit()
	skipList := s.Opts.SkipList
	// Without a commit to name, no container package can be shown as due, so
	// the trigger is not asked and every container package runs.
	if tested != "" {
		if due := s.dueSkips(tested); due != "" {
			skipList = strings.TrimSpace(skipList + " " + due)
		}
	}
	plan, err := s.planIntegration()
	if err != nil {
		// A list that cannot be read runs nothing, so the tier fails closed:
		// RED with no names, the same as an empty tier.
		fmt.Fprintf(s.Stderr, "%s: %s: %v\n", Name, TierIntegration, err)
		return Summary(TierIntegration, s.Opts.LogDir, 0, 0, 0, "", elapsed())
	}
	// The sweep builds gt once, before any package runs, and every go test
	// environment names the binary when the build worked. Only the
	// root's tagged packages have a helper that would build its own copy, so a
	// plan without one is not worth a build.
	env := s.exportEnv(tested, skipList)
	if len(plan.root) > 0 {
		// The binary's directory goes once every package that uses it has run,
		// so a runner's work tree never loses it mid-tier.
		gtBin, cleanup := s.buildGT()
		defer cleanup()
		if gtBin != "" {
			env = append(env, EnvGTBin+"="+gtBin)
		}
	}
	runner := &Runner{
		Exec:      s.Exec,
		LogDir:    s.Opts.LogDir,
		Timeout:   s.Opts.Timeout,
		SkipList:  skipList,
		Env:       env,
		Stderr:    s.Stderr,
		Timings:   s.Timings,
		Sample:    s.Sample,
		Now:       s.Now,
		Jobs:      s.Opts.Jobs,
		Walls:     s.Walls,
		Began:     s.Began,
		Resume:    s.Resume,
		Shards:    s.Shards,
		TestWalls: s.TestWalls,
	}
	// The host-side tagged packages read go test's -json stream, so the slow tests
	// inside them reach the next sweep's timings. The container list keeps the
	// plain output it logs today: its wall is the container slot's, and the bead
	// that added the test timings stops at this tier.
	root := runner.TierJSON(true, TierIntegration, ".", slotPrefix(s.Opts.Nice, s.Opts.NoSlot), taggedArgs, plan.root)
	// The container tier runs its packages whole, so the shard plan is lifted for
	// that call and put back for the nested modules' calls.
	shards := runner.Shards
	runner.Shards = nil
	for _, pkg := range plan.docker {
		if _, ok := shards[pkg]; ok {
			// A shard.txt entry for a container package cannot take effect, so the
			// package runs whole and the entry is named rather than dropped.
			fmt.Fprintf(s.Stderr, "%s: %s: shard plan: %s runs whole, the container tier does not shard\n", Name, TierDocker, pkg)
		}
	}
	docker := runner.TierJSON(false, TierDocker, ".", slotPrefix(s.Opts.Nice, s.Opts.NoSlot), nil, plan.docker)
	runner.Shards = shards
	// Only a passing container run at a named commit earns the record. A red
	// one leaves the state alone, so the next sweep runs those packages again,
	// and a commit that cannot be named is never stamped.
	if docker.Failed == 0 && tested != "" {
		s.record(tested, skipList)
	}
	passed := root.Passed + docker.Passed
	failed := root.Failed + docker.Failed
	skipped := root.Skipped + docker.Skipped
	var names []string
	names = append(names, root.FailedNames...)
	for _, m := range plan.modules {
		c := runner.TierJSON(true, TierIntegration, m.dir, slotPrefix(s.Opts.Nice, s.Opts.NoSlot), taggedArgs, m.pkgs)
		passed += c.Passed
		failed += c.Failed
		skipped += c.Skipped
		names = append(names, c.FailedNames...)
	}
	fmt.Fprintln(s.Stderr, skippedLine(runner.SkippedTests()))
	if len(docker.FailedNames) > 0 {
		names = append(names, "untagged:"+docker.FailedNames[0])
		names = append(names, docker.FailedNames[1:]...)
	}
	return Summary(TierIntegration, s.Opts.LogDir, passed, failed, skipped, strings.Join(names, " "), elapsed())
}

// skippedLine is the integration tier's closing line: every test it skipped, by
// package, forty named at most and then a count of the rest.
func skippedLine(skipped []string) string {
	line := fmt.Sprintf("%s: %s: %d test(s) skipped in all", Name, TierIntegration, len(skipped))
	if len(skipped) == 0 {
		return line
	}
	named := strings.Join(skipped[:min(len(skipped), 40)], ", ")
	if more := len(skipped) - 40; more > 0 {
		named += fmt.Sprintf(", and %d more", more)
	}
	return line + ": " + named
}

// planIntegration lists what the integration tier runs. A list that cannot be
// read is an error, not an empty list: an empty list would pass without a run.
func (s *Sweep) planIntegration() (integrationPlan, error) {
	goMods, err := s.Src.LsFiles(".", "*/go.mod")
	if err != nil {
		return integrationPlan{}, fmt.Errorf("list nested modules: %w", err)
	}
	modules := NestedModules(goMods)
	testFiles, err := s.Src.LsFiles(".", "*_test.go")
	if err != nil {
		return integrationPlan{}, fmt.Errorf("list test files: %w", err)
	}
	var plan integrationPlan
	for _, pkg := range TaggedDirs(testFiles, s.Src.ReadFile) {
		if !InsideModule(pkg, modules) {
			plan.root = append(plan.root, pkg)
		}
	}
	text, err := s.Src.ReadFile(dockerList)
	if err != nil {
		return integrationPlan{}, fmt.Errorf("read %s: %w", dockerList, err)
	}
	plan.docker = DockerPackages(string(text))
	for _, dir := range modules {
		run, err := s.planModule(dir, modules)
		if err != nil {
			return integrationPlan{}, err
		}
		if len(run.pkgs) > 0 {
			plan.modules = append(plan.modules, run)
		}
	}
	return plan, nil
}

// planModule lists one nested module's tagged packages. A package inside a
// module nested deeper is left to that module's own run.
func (s *Sweep) planModule(dir string, modules []string) (moduleRun, error) {
	files, err := s.Src.LsFiles(dir, "*_test.go")
	if err != nil {
		return moduleRun{}, fmt.Errorf("list test files in %s: %w", dir, err)
	}
	var deeper []string
	for _, o := range modules {
		if strings.HasPrefix(o, dir+"/") {
			deeper = append(deeper, o)
		}
	}
	read := func(f string) ([]byte, error) { return s.Src.ReadFile(path.Join(dir, f)) }
	run := moduleRun{dir: dir}
	for _, pkg := range TaggedDirs(files, read) {
		if !InsideModule(packageName(dir, pkg), deeper) {
			run.pkgs = append(run.pkgs, pkg)
		}
	}
	return run, nil
}

// headCommit is the commit the run tests, empty when git cannot name it.
func (s *Sweep) headCommit() string {
	var out bytes.Buffer
	if s.Exec(".", nil, []string{"git", "rev-parse", "HEAD"}, &out) != 0 {
		return ""
	}
	return strings.TrimSpace(out.String())
}

// dueSkips asks the container trigger which container packages are not due and
// returns them as TIER_SWEEP_SKIP entries. A trigger that fails leaves the list
// as it was: it writes its own line to stderr, so every container package runs.
func (s *Sweep) dueSkips(tested string) string {
	var out bytes.Buffer
	if s.Exec(".", s.triggerEnv(tested, s.Opts.SkipList), triggerArgv("skips"), &out) != 0 {
		fmt.Fprintf(s.Stderr, "%s", out.String())
		return ""
	}
	return strings.TrimSpace(out.String())
}

// record stamps the container packages as passed at tested. The trigger's exit
// is not checked: its own line names the failure, and the tier stays GREEN.
func (s *Sweep) record(tested, skipList string) {
	s.Exec(".", s.triggerEnv(tested, skipList), triggerArgv("record"), s.Stderr)
}

// exportEnv is the environment the sweep exports to its children, as the script
// exports TIER_SWEEP_TESTED and TIER_SWEEP_SKIP: the process's, with the commit
// under test and the skip list added. Test runs and trigger children both
// inherit it.
func (s *Sweep) exportEnv(tested, skipList string) []string {
	env := append([]string(nil), s.Environ...)
	return append(env, EnvTested+"="+tested, EnvSkip+"="+skipList)
}

// triggerEnv is the environment a trigger child runs in: the exported one, with
// TIER_SWEEP_TRIGGER added. The trigger's exit code and output are its own;
// this only sets its inputs.
func (s *Sweep) triggerEnv(tested, skipList string) []string {
	env := s.exportEnv(tested, skipList)
	if s.Opts.Trigger != "" {
		env = append(env, EnvTrigger+"="+s.Opts.Trigger)
	}
	return env
}

// triggerArgv is the command for one trigger verb on the container tier.
func triggerArgv(verb string) []string {
	return []string{"go", "run", triggerPkg, verb, TierDocker}
}

// slotPrefix runs a package under gt slot run with the container tests on, and
// with --nice when TIER_SWEEP_NICE set one. A nil nice passes no flag, so gt
// slot run keeps its own default. With noSlot the wrapper is dropped and the
// container-test environment remains: the runner container has no town for
// gt slot run to find (TIER_SWEEP_NOSLOT). A positive nice value is not dropped
// with it: nice(1) applies it ahead of env, so TIER_SWEEP_NICE still reaches every
// package, and 0 adds no wrapper just as --nice 0 disables gt slot run's own.
func slotPrefix(nice *int, noSlot bool) []string {
	if noSlot {
		var prefix []string
		if nice != nil && *nice > 0 {
			prefix = []string{"nice", "-n", strconv.Itoa(*nice)}
		}
		return append(prefix, "env", "GT_TEST_DOCKER=1")
	}
	prefix := []string{"gt", "slot", "run"}
	if nice != nil {
		prefix = append(prefix, "--nice", strconv.Itoa(*nice))
	}
	return append(prefix, "--", "env", "GT_TEST_DOCKER=1")
}
