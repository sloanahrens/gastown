package tiersweep

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// racePkg is the package raceRuns' entry runs its test in.
const racePkg = "./internal/cmd"

// raceArgs are the go test arguments of raceRuns' entry: the race detector on
// the integration build, for the one test that walks the command tree under
// parallel tests. Only -race shows a regression there.
var raceArgs = []string{"-race", "-tags", "integration", "-run", "^TestCommandTreeWalkIsReadOnlyUnderParallelTests$"}

// raceLabelRE is what an entry's label may hold: the daemon reads the labeled
// name as a path and refuses a space or bracket (tierSweepUnitRE).
var raceLabelRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// raceTrialFile switches the integration-tagged race trial; the file says how.
const raceTrialFile = "internal/tiersweep/race-trial.txt"

// raceRun is one entry of the race tier: the packages it runs with its own go
// test arguments.
type raceRun struct {
	pkgs []string
	args []string
	// dir is the directory the entry's go test runs in; empty is the root.
	dir string
	// label keeps two entries on one package's log and resume key apart.
	label string
	// pooled starts the entry's serial.txt packages on the pool too, set per
	// entry so one that does not ask for it never inherits it.
	pooled bool
	// trial marks the report-only trial entry: its counts never enter the summary.
	trial bool
}

// raceRuns is the race tier's fixed entries; raceRunsWithPackages adds the
// entry for every listed package.
var raceRuns = []raceRun{{pkgs: []string{racePkg}, args: raceArgs, label: "integration-walk"}}

// raceExcluded names the root module's packages that are not run. It is
// empty: a test race is a defect to fix, never a skip, and an entry needs a
// bead and a reason.
var raceExcluded []string

// racePackageList lists what the race tier runs: the root module's test
// packages RacePackages finds, less raceExcluded, and each nested module's
// test packages, relative to that module. The nested modules are read as
// planIntegration reads them, so a test in a nested module never enters the
// root race run. A listing that cannot be read is an error naming the read,
// not an empty list: an empty list would pass without a run.
// raceRunsWithPackages is its caller.
func racePackageList(s *Sweep) ([]string, []moduleRun, error) {
	goMods, err := s.Src.LsFiles(".", "*/go.mod")
	if err != nil {
		return nil, nil, fmt.Errorf("list nested modules: %w", err)
	}
	files, err := s.Src.LsFiles(".", "*_test.go")
	if err != nil {
		return nil, nil, fmt.Errorf("list test files: %w", err)
	}
	all := slices.Concat(files, goMods)
	pkgs := RacePackages(all)
	if len(raceExcluded) > 0 {
		pkgs = slices.DeleteFunc(pkgs, func(pkg string) bool { return slices.Contains(raceExcluded, pkg) })
	}
	var mods []moduleRun
	for _, m := range NestedModules(goMods) {
		if p := RaceModulePackages(all, m); len(p) > 0 {
			mods = append(mods, moduleRun{dir: m, pkgs: p})
		}
	}
	return pkgs, mods, nil
}

// RaceModulePackages returns the directories of one nested module's test
// packages relative to that module (./store for tracker/store), leaving out
// files under testdata/ or vendor/, every file outside the module, and every
// file inside a module nested below module, which that module's own run
// covers. files must hold the go.mod entries, as racePackageList passes them,
// so the deeper modules can be found. The result is sorted bytewise and holds
// each directory once.
func RaceModulePackages(files []string, module string) []string {
	deeper := slices.DeleteFunc(NestedModules(files), func(m string) bool { return !strings.HasPrefix(m, module+"/") })
	var dirs []string
	for _, f := range files {
		if dir := path.Dir(f); strings.HasSuffix(f, "_test.go") && !inTestdataOrVendor(f) &&
			(dir == module || strings.HasPrefix(dir, module+"/")) && !InsideModule(dir, deeper) {
			dirs = append(dirs, "./"+strings.TrimPrefix(strings.TrimPrefix(dir, module), "/"))
		}
	}
	return sortedUnique(dirs)
}

// raceRunsWithPackages is the race tier's table with the listed entries added:
// raceRuns, then the root module's packages under -race labeled all-packages,
// then one entry per nested module run in the module's own directory. It
// builds a new table, so raceRuns is neither changed nor appended to and a
// second call sees the same table. A listing that cannot be read is returned
// as the error, never as a table missing its entries.
func raceRunsWithPackages(s *Sweep) ([]raceRun, error) {
	pkgs, mods, err := racePackageList(s)
	if err != nil {
		return nil, err
	}
	// The root entry's serial.txt packages run alone: compiling them beside the
	// others under -race ran the sweep runner out of memory, and the compiler
	// was killed on ./internal/cmd.
	runs := append(slices.Clone(raceRuns), raceRun{pkgs: pkgs, args: []string{"-race"}, label: "all-packages"})
	for _, m := range mods {
		runs = append(runs, raceRun{pkgs: m.pkgs, args: []string{"-race"}, dir: m.dir})
	}
	return runs, nil
}

// Race runs the race tier, raceRunsWithPackages' table, and returns its summary
// line and whether it is RED.
func (s *Sweep) Race() (line string, red bool) {
	start := s.Now()
	runs, err := raceRunsWithPackages(s)
	if err != nil {
		// A table that cannot be built runs nothing, so the tier fails closed:
		// RED with no names, the cause on stderr.
		fmt.Fprintf(s.Stderr, "%s: %s: %v\n", Name, TierRace, err)
		return Summary(TierRace, s.Opts.LogDir, 0, 0, 0, "", int(s.Now().Sub(start)/time.Second))
	}
	if trial, ok := s.raceTrial(); ok && s.trialDue() {
		runs = append(runs, trial)
	}
	return s.raceTier(runs)
}

// trialDue reports whether the integration-tagged trial is due at s.Now,
// printing the last run when not; a bad read or parse is due, named once on stderr.
func (s *Sweep) trialDue() bool {
	if s.TrialStamp == "" {
		return true
	}
	read := s.ReadHostFile
	if read == nil {
		read = os.ReadFile
	}
	data, err := read(s.TrialStamp)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(s.Stderr, "%s: %s: integration-tagged trial: read stamp %s: %v\n", Name, TierRace, s.TrialStamp, err)
		}
		return true
	}
	last, err := time.Parse(time.RFC3339, strings.TrimSpace(string(data)))
	if err != nil {
		fmt.Fprintf(s.Stderr, "%s: %s: integration-tagged trial: parse stamp %s: %v\n", Name, TierRace, s.TrialStamp, err)
		return true
	}
	due := BudgetDue(last, s.Now())
	if !due {
		fmt.Fprintf(s.Stderr, "%s: %s: integration-tagged trial: not due, last run %s\n", Name, TierRace, last.UTC().Format(time.RFC3339))
	}
	return due
}

// stampTrial records start at s.TrialStamp; a failed write is named once on stderr.
func (s *Sweep) stampTrial(start time.Time) {
	write := s.WriteHostFile
	if write == nil {
		write = os.WriteFile
	}
	if err := write(s.TrialStamp, []byte(start.UTC().Format(time.RFC3339)), 0o644); err != nil {
		fmt.Fprintf(s.Stderr, "%s: %s: integration-tagged trial: write stamp %s: %v\n", Name, TierRace, s.TrialStamp, err)
	}
}

// raceTrial returns the report-only trial entry raceTrialFile turns on, or false
// when the file is off or bad (named once on stderr and never turning a sweep RED).
func (s *Sweep) raceTrial() (raceRun, bool) {
	off := func(format string, a ...any) (raceRun, bool) {
		fmt.Fprintf(s.Stderr, "%s: %s: "+format+"\n", append([]any{Name, TierRace}, a...)...)
		return raceRun{}, false
	}
	data, err := s.Src.ReadFile(raceTrialFile)
	if errors.Is(err, fs.ErrNotExist) {
		return raceRun{}, false
	}
	if err != nil {
		return off("read %s: %v", raceTrialFile, err)
	}
	on := false
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "integration-tagged":
			on = true
		case line != "" && !strings.HasPrefix(line, "#"):
			return off("%s: unknown line %q", raceTrialFile, line)
		}
	}
	if !on {
		return raceRun{}, false
	}
	plan, err := s.planIntegration()
	if err != nil {
		return off("trial: %v", err)
	}
	pkgs := slices.DeleteFunc(plan.root, func(p string) bool { return slices.Contains(plan.docker, p) })
	return raceRun{pkgs: pkgs, args: []string{"-race", "-tags", "integration"}, label: "tagged", trial: true}, true
}

// raceRefusal reports why raceTier refuses its table: one line naming the
// cause on stderr, and a RED summary with no counts. The reason rides the
// stderr line because the summary's shape is the daemon's to parse
// (tierSweepSummaryRE), which reads only a package list after the skipped
// count, so a reason there would leave the line unparsed and its verdict lost.
func raceRefusal(s *Sweep, reason string, seconds int) (string, bool) {
	fmt.Fprintf(s.Stderr, "%s: %s: %s\n", Name, TierRace, reason)
	return Summary(TierRace, s.Opts.LogDir, 0, 0, 0, "", seconds)
}

// TrialResultLine formats the report-only trial's result line, without a
// newline, so the daemon parses the same text the sweep prints.
func TrialResultLine(seconds int, peak int64, passed, failed int, failedNames []string) string {
	line := fmt.Sprintf("%s: %s: integration-tagged trial: %ds, peak memory %d bytes, passed=%d failed=%d",
		Name, TierRace, seconds, peak, passed, failed)
	if failed != 0 {
		line += " failed: " + strings.Join(failedNames, " ")
	}
	return line
}

// raceTier runs each entry in runs and sums their counts into one summary.
func (s *Sweep) raceTier(runs []raceRun) (line string, red bool) {
	start := s.Now()
	elapsed := func() int { return int(s.Now().Sub(start) / time.Second) }
	// A run's log file and resume key are its package name, followed by ~label
	// when it has one (Runner.tasks). Two runs that build the same name would
	// share one log and key, the second counted passed from the first's record,
	// so both are refused before anything runs.
	seen := make(map[string]bool, len(runs))
	for _, run := range runs {
		// An entry with no package has no name to log or resume under, and
		// Runner.Tier would run no command for it, so the tier would report
		// GREEN having run nothing. The trial reports zero and is report only.
		if len(run.pkgs) == 0 && !run.trial {
			return raceRefusal(s, fmt.Sprintf("entry %q has no package", run.label), elapsed())
		}
		if len(run.pkgs) == 0 {
			continue
		}
		if run.label != "" && !raceLabelRE.MatchString(run.label) {
			return raceRefusal(s, fmt.Sprintf("label %q is not [A-Za-z0-9._-]+", run.label), elapsed())
		}
		name := packageName(cmp.Or(run.dir, "."), run.pkgs[0])
		if run.label != "" {
			name += "~" + run.label
		}
		if seen[name] {
			return raceRefusal(s, fmt.Sprintf("%s is listed twice", name), elapsed())
		}
		seen[name] = true
	}
	runner := &Runner{
		Exec:     s.Exec,
		LogDir:   s.Opts.LogDir,
		Timeout:  s.Opts.Timeout,
		SkipList: s.Opts.SkipList,
		Env:      s.exportEnv(s.Opts.Tested, s.Opts.SkipList),
		Stderr:   s.Stderr,
		Timings:  s.Timings,
		Sample:   s.Sample,
		Peak:     s.Peak,
		Now:      s.Now,
		Jobs:     s.Opts.Jobs,
		Walls:    s.Walls,
		Resume:   s.Resume,
		JSON:     true,
	}
	passed, failed, skipped := 0, 0, 0
	var names []string
	for _, run := range runs {
		runner.Label = run.label
		runner.Pooled = run.pooled
		if run.trial {
			inner := runner.Peak
			var mu sync.Mutex
			var peak int64
			if inner != nil {
				runner.Peak = func() func() (int64, error) {
					stop := inner()
					return func() (int64, error) {
						v, err := stop()
						if err == nil {
							mu.Lock()
							peak = max(peak, v)
							mu.Unlock()
						}
						return v, err
					}
				}
			}
			trialStart := s.Now()
			c := runner.Tier(TierRace, ".", slotPrefix(s.Opts.Nice, s.Opts.NoSlot), run.args, run.pkgs)
			runner.Peak = inner
			if s.TrialStamp != "" {
				s.stampTrial(trialStart)
			}
			fmt.Fprintf(s.Stderr, "%s\n", TrialResultLine(int(s.Now().Sub(trialStart)/time.Second), peak, c.Passed, c.Failed, c.FailedNames))
			continue
		}
		c := runner.Tier(TierRace, cmp.Or(run.dir, "."), slotPrefix(s.Opts.Nice, s.Opts.NoSlot), run.args, run.pkgs)
		passed += c.Passed
		failed += c.Failed
		skipped += c.Skipped
		names = append(names, c.FailedNames...)
	}
	for _, line := range runner.SkipLines(TierRace) {
		fmt.Fprintln(s.Stderr, line)
	}
	return Summary(TierRace, s.Opts.LogDir, passed, failed, skipped, strings.Join(names, " "), elapsed())
}
