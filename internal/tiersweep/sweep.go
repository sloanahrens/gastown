package tiersweep

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// usage is the line a command line this package cannot read prints.
const usage = "usage: tier-sweep [--root dir] [shell] [integration] [race] [budget]"

// sweepGoesOn ends a cleanup failure's stderr line: the run's verdict is its
// tiers', never its log directory's (gt-xk9my).
const sweepGoesOn = "the sweep goes on"

// DefaultRoot is the repository root a run works from when --root names none:
// the working directory. The script changed to its own parent directory; the
// command takes the root from a flag instead.
const DefaultRoot = "."

// A container that vanished mid-run is told from one that only stopped
// answering by the engine's events, kept in the run's log directory and read
// on 5 s ticks when DOCKER_HOST names the engine (gt-5bbmmm).
const (
	engineEventsLog   = "engine-events.log"
	engineEventsEvery = 5 * time.Second
	envDockerHost     = "DOCKER_HOST"
)

// Deps are the seams one run reads through. A test fills every field with a
// fake, so no run starts a process, reads the clock or touches a repository.
type Deps struct {
	// Host reads the environment and makes the log directory.
	Host Host
	// Exec runs go, gt and git from the repository root. ProcessExec in
	// production.
	Exec Exec
	// BuildExec runs the sweep's one go build under a wall-clock bound.
	// ProcessBuildExec in production. Nil runs the build through Exec, which
	// takes no deadline.
	BuildExec BuildExec
	// CgoEnv returns the cgo entries the sweep's one go build needs. Nil takes
	// buildflags.ICUCgoEnv, which a unit test never wants: on a Mac it starts
	// `brew --prefix icu4c`.
	CgoEnv func(base []string) []string
	// Src lists and reads the repository's files. When nil, the run lists with
	// `git ls-files` through Exec and reads files through ReadFile.
	Src Source
	// ReadFile reads a file for the git-backed Src, as os.ReadFile does, which a
	// nil ReadFile defaults to. The run joins the root onto the name first.
	ReadFile func(name string) ([]byte, error)
	// Environ is the whole process environment, handed to the children the sweep
	// starts.
	Environ []string
	// Now is the clock a tier's elapsed time is read from.
	Now func() time.Time
	// Began is told each package the integration tier's pool hands to Exec, in
	// the order it hands them out. Nil records nothing; a test reads the order.
	Began func(pkg string)
}

// Run runs the tiers args names, in the order given, and returns the exit code.
// Each tier's summary line goes to stdout as the tier ends; the progress lines,
// the failure excerpts and every error go to stderr. The code is 0 when every
// tier ended GREEN, 1 when any ended RED, and 2 for a command line this
// package cannot read, a log directory it cannot make, or a tier it does not
// offer, reached after the tiers before it have printed their lines. The daemon
// reads the lines byte for byte (internal/daemon/tier_sweep.go).
//
// Every run leaves <logdir>/timings.jsonl: one line per package it started, plus
// one per slow test a -json package reports (gt-juo5e). It replaces
// TIER_SWEEP_TIMINGS with those lines when the environment names one.
// A timings file that cannot be written is named on stderr once and changes no
// verdict. TIER_SWEEP_JOBS above 1 runs that many packages at once, longest
// first by the file's walls, with each package serial.txt names run alone.
//
// TIER_SWEEP_RESUME names the record of packages this run may take as passed:
// one line is appended for each package that passes, and a package already
// recorded at this TIER_SWEEP_TESTED commit, skip list and GOFLAGS is counted as
// passed and not run, so a sweep a restart cut finishes the work it had left. The
// variable names the record file and the run uses it. A GREEN run deletes that
// record only when it is one regular file, in a real directory, made of resume
// records; anything else the variable names is left alone and named once. A run
// that names no commit resumes nothing.
//
// A run that made its own log directory first prunes the old ones beside it
// (PruneMaxAge), and removes its own after the last summary line when every
// tier was GREEN; a RED run keeps it for diagnosis. An unknown tier name prunes
// nothing, and when it is the first tier no tier ran, so the run removes its own
// directory. A prune or removal that fails is one stderr line and changes no
// verdict, and a host that does not wire the calls they need leaves every
// directory alone rather than falling back to os (gt-xk9my).
func Run(args []string, stdout, stderr io.Writer, d Deps) int {
	root, tiers, err := splitRoot(args)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n%s\n", Name, err, usage)
		return UsageExit
	}
	host := d.Host
	if host.WriteFile == nil {
		host.WriteFile = os.WriteFile
	}
	if host.Rename == nil {
		host.Rename = os.Rename
	}
	// The prune and the removal run only through the host's own calls. Run
	// fills no default for them, unlike WriteFile and Rename above: a host that
	// wired Env, MkdirTemp and MkdirAll but not these has no filesystem seam,
	// and defaulting to os would list, stat and delete on the machine the run
	// happens to be on (gt-xk9my).
	cleanup := cleanupReady(host)
	now := d.Now
	if now == nil {
		now = time.Now
	}
	opts, err := ParseOptions(tiers, host)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return UsageExit
	}
	// Any absolute --root selects the work-tree build, whether it is the tree a
	// runner gave or a host sweep's own absolute root: the gt binary is built in
	// a gt-bin directory under it, and the sweep removes that directory after the
	// tier either way. The path reaches each go test as TIER_SWEEP_GT_BIN, which
	// a relative one would resolve from that package's own directory, so a
	// relative --root takes the temporary directory instead (gt-pnzx3m,
	// gt-aqosn2).
	if root != DefaultRoot && filepath.IsAbs(root) {
		opts.WorkDir = root
	}
	if opts.OwnsLogDir && !cleanup {
		fmt.Fprintf(stderr, "%s: log directory cleanup skipped: host has no ReadDir, Lstat and RemoveAll (%s)\n", Name, sweepGoesOn)
	}
	if opts.OwnsLogDir && cleanup && allKnownTiers(opts.Tiers) {
		pruneOldLogDirs(host, opts.LogDirParent, now(), opts.LogDir, stderr)
	}
	exec := d.Exec
	if root != DefaultRoot {
		exec = inRoot(root, exec)
	}
	src := d.Src
	if src == nil {
		read := d.ReadFile
		if read == nil {
			read = os.ReadFile
		}
		src = gitSource{exec: exec, read: func(name string) ([]byte, error) { return read(filepath.Join(root, name)) }}
	}
	timings := OpenTimings(filepath.Join(opts.LogDir, TimingsName), host, stderr)
	// The shard plan is read whole: a plan that cannot be read is the integration
	// tier's RED, not a reason to run its packages whole (gt-rw118).
	shards, shardErr := SeedShards()
	// A parallel run starts the longest packages first, so it reads the last
	// run's walls before the first package starts (gt-0rtgc). A sharded run reads
	// them too, to balance each package's shards by its tests' walls.
	var walls map[string]int64
	var testWalls map[string]float64
	if (opts.Jobs > 1 || len(shards) > 0) && opts.TimingsFile != "" {
		walls, testWalls = readWalls(host, opts.TimingsFile, stderr)
	}
	resume := OpenResume(opts, host, stderr)
	buildExec := d.BuildExec
	if buildExec != nil && root != DefaultRoot {
		buildExec = inRootBuild(root, buildExec)
	}
	// The container's counters are read through the host's CgroupDir when it
	// names one; a host that names none samples nothing.
	sample := cgroupSampler(host)
	// The container's memory peak is watched through the host's CgroupDir and
	// Tick when it names both; a host that names either none watches nothing.
	peak := peakSampler(host)
	s := &Sweep{Opts: opts, Exec: exec, BuildExec: buildExec, Src: src, Environ: d.Environ, CgoEnv: d.CgoEnv, Stderr: stderr,
		Now: now, Timings: timings, Walls: walls, Began: d.Began, Resume: resume, Sample: sample, Peak: peak,
		Shards: shards, ShardErr: shardErr, TestWalls: testWalls}
	code := runTiers(s, opts.Tiers, stdout, stderr, host)
	if code == UsageExit {
		timings.Close()
		if opts.OwnsLogDir && cleanup && !KnownTier(opts.Tiers[0]) {
			if err := removeTree(host, opts.LogDir); err != nil {
				fmt.Fprintf(stderr, "%s: remove %s: %v (%s)\n", Name, opts.LogDir, err, sweepGoesOn)
			}
		}
		return code
	}
	if opts.TimingsFile != "" {
		timings.Replace(opts.TimingsFile, host)
	}
	// The file is closed before the directory holding it can go, and Run closes
	// it on every path out, so a GREEN run's removal never leaves a handle open.
	timings.Close()
	if code != 0 {
		return code
	}
	// Every package passed at this commit and skip list, so the record has
	// nothing left to save and the next run starts clean (gt-loqew). Only the
	// record this run derives goes, one regular file (om b49f3e, om 70902e).
	if resume != nil {
		resume.Remove(host)
	}
	if opts.OwnsLogDir && cleanup {
		if err := removeTree(host, opts.LogDir); err != nil {
			fmt.Fprintf(stderr, "%s: remove %s: %v (%s)\n", Name, opts.LogDir, err, sweepGoesOn)
		}
	}
	return 0
}

// readWalls reads the previous run's timings file. A file that is not there is
// the first run, and no line is printed; any other failure is one stderr line.
// Either way the run keeps its list order and goes on (gt-0rtgc).
func readWalls(host Host, path string, stderr io.Writer) (map[string]int64, map[string]float64) {
	read := host.ReadFile
	if read == nil {
		read = os.ReadFile
	}
	data, err := read(path)
	if err == nil {
		return ParseWalls(data), ParseTestWalls(data)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	fmt.Fprintf(stderr, "%s: timings: read %s: %v (%s)\n", Name, path, err, timingsGoesOn)
	return nil, nil
}

// cleanupReady reports whether host can list a directory, describe an entry and
// delete one. A host missing any of them leaves every log directory alone: Run
// calls no os function in their place (gt-xk9my).
func cleanupReady(host Host) bool {
	return host.ReadDir != nil && host.Lstat != nil && host.RemoveAll != nil
}

// allKnownTiers reports whether KnownTier accepts every name in tiers.
func allKnownTiers(tiers []string) bool {
	for _, tier := range tiers {
		if !KnownTier(tier) {
			return false
		}
	}
	return true
}

// runTiers runs the tiers in the order given, printing each summary line as its
// tier ends, and returns the exit code they make: 0 when every tier was GREEN,
// 1 when any was RED, and UsageExit for a tier the sweep does not offer. A host,
// when given, lets the integration tier keep the container engine's events; a
// caller that passes none watches nothing (gt-5bbmmm).
func runTiers(s *Sweep, tiers []string, stdout, stderr io.Writer, hosts ...Host) int {
	red := false
	for _, tier := range tiers {
		var line string
		var tails []string
		var tierRed bool
		switch tier {
		case TierShell:
			line, tails, tierRed = s.Shell()
		case TierIntegration:
			var stop func()
			if len(hosts) > 0 {
				stop = startEngineEvents(s, hosts[0])
			}
			line, tierRed = s.Integration()
			// The watch ends with the tier's last package, before the summary
			// line is printed, so the log covers every package it ran (gt-5bbmmm).
			if stop != nil {
				stop()
			}
		case TierRace:
			line, tierRed = s.Race()
		case TierBudget:
			line, tierRed = s.Budget()
		default:
			fmt.Fprintln(stderr, (&UnknownTierError{Tier: tier}).Error())
			return UsageExit
		}
		fmt.Fprintln(stdout, line)
		// A RED shell tier's log tails follow its summary, the order the
		// runner prints them, so the job log reads verdict first and failed
		// assertion below it. The tails stay on stderr with the other failure
		// excerpts; the summary line on stdout is what the daemon parses.
		for _, l := range tails {
			fmt.Fprintln(stderr, l)
		}
		red = red || tierRed
	}
	if red {
		return 1
	}
	return 0
}

// pruneOldLogDirs deletes the finished runs' log directories under dir, never
// the current run's own, and names each removal on stderr, so a host does not
// accumulate a directory per sweep. A failure is one stderr line: the run's
// verdicts are its tiers', and the directories that were removed are still
// named when one is not.
func pruneOldLogDirs(host Host, dir string, now time.Time, current string, stderr io.Writer) {
	removed, err := pruneExcept(host, dir, now, PruneMaxAge, current)
	for _, path := range removed {
		fmt.Fprintf(stderr, "%s: pruned %s\n", Name, path)
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: prune %s: %v (%s)\n", Name, dir, err, sweepGoesOn)
	}
}

// splitRoot takes --root (as "--root dir" or "--root=dir") out of args and
// returns it with the remaining arguments, which are the tiers. Any other
// argument is a tier name, as the script took every argument.
func splitRoot(args []string) (root string, tiers []string, err error) {
	root = DefaultRoot
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--root":
			if i+1 == len(args) || args[i+1] == "" {
				return "", nil, errors.New("--root needs a directory")
			}
			i++
			root = args[i]
		case strings.HasPrefix(a, "--root="):
			if root = strings.TrimPrefix(a, "--root="); root == "" {
				return "", nil, errors.New("--root needs a directory")
			}
		default:
			tiers = append(tiers, a)
		}
	}
	return root, tiers, nil
}

// cgroupSampler reads the container's counters through host, from the directory
// it names. A host that names none gets nil: it samples nothing.
func cgroupSampler(host Host) func() (CgroupSample, error) {
	if host.CgroupDir == "" {
		return nil
	}
	read := host.ReadFile
	if read == nil {
		read = os.ReadFile
	}
	return func() (CgroupSample, error) { return ReadCgroup(read, host.CgroupDir) }
}

// engineLog appends each events read to the run's log, so a read that fails
// leaves the lines before it in place (gt-5bbmmm).
type engineLog struct {
	path string
	add  func(name string, data []byte) error
}

func (l engineLog) Write(p []byte) (int, error) {
	if err := l.add(l.path, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// startEngineEvents starts the watch that keeps the engine's events while the
// integration tier runs, and returns nil when nothing starts: the engine's
// address is unset, the host starts no ticks, or the log cannot be opened. The
// stop names a failed read once and never reaches a verdict; an unwritable log
// is named once here (gt-5bbmmm).
func startEngineEvents(s *Sweep, host Host) (stop func()) {
	if host.Env(envDockerHost) == "" || host.Tick == nil {
		return nil
	}
	path := filepath.Join(s.Opts.LogDir, engineEventsLog)
	if err := host.WriteFile(path, nil, 0o644); err != nil {
		fmt.Fprintf(s.Stderr, "%s: %s: engine events: open %s: %v (%s)\n", Name, TierIntegration, path, err, sweepGoesOn)
		return nil
	}
	add := host.AppendFile
	if add == nil {
		add = appendToFile
	}
	tick, stopTick := host.Tick(engineEventsEvery)
	log := engineLog{path: path, add: add}
	stopWatch := watchDockerEvents(
		func(since, until time.Time) int { return readDockerEvents(s.Exec, log, since, until) },
		tick, s.Now, s.Now())
	return func() {
		defer stopTick()
		if failed := stopWatch(); failed > 0 {
			fmt.Fprintf(s.Stderr, "%s: %s: engine events: reads failed: %d (%s)\n", Name, TierIntegration, failed, sweepGoesOn)
		}
	}
}

// inRoot runs exec with every directory taken from root, so a run works from the
// repository root wherever the process started.
func inRoot(root string, exec Exec) Exec {
	return func(dir string, env []string, argv []string, out io.Writer) int {
		return exec(filepath.Join(root, dir), env, argv, out)
	}
}

// inRootBuild is inRoot for the build seam, so a run started with --root builds
// gt in that tree rather than where the sweep was started.
func inRootBuild(root string, exec BuildExec) BuildExec {
	return func(dir string, env []string, argv []string, out io.Writer, timeout time.Duration) int {
		return exec(filepath.Join(root, dir), env, argv, out, timeout)
	}
}

// gitSource is the Source over a repository: `git ls-files` for the listings,
// run through exec, and read for the file contents.
type gitSource struct {
	exec Exec
	read func(name string) ([]byte, error)
}

// LsFiles lists the tracked files under dir that match pattern, as git prints
// them, relative to dir. git's pattern matching crosses slashes, which the
// script's '*/go.mod' relies on.
func (g gitSource) LsFiles(dir, pattern string) ([]string, error) {
	var out bytes.Buffer
	if code := g.exec(dir, nil, []string{"git", "ls-files", "--", pattern}, &out); code != 0 {
		return nil, fmt.Errorf("git ls-files %s in %s exited %d: %s", pattern, dir, code, strings.TrimSpace(out.String()))
	}
	var files []string
	for _, l := range strings.Split(out.String(), "\n") {
		if l != "" {
			files = append(files, l)
		}
	}
	return files, nil
}

// ReadFile reads one file of the repository.
func (g gitSource) ReadFile(name string) ([]byte, error) { return g.read(name) }
