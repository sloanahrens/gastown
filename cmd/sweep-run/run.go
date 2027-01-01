package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/steveyegge/gastown/internal/sweeprunner"
	"github.com/steveyegge/gastown/internal/tiersweep"
)

// name is the runner's name in its own messages.
const name = "sweep-run"

// The codes the command exits.
const (
	// UsageExit is a command line this runner cannot use: nothing runs and no
	// result is written.
	UsageExit = 2
	// FailureExit is a run that could not produce a result, named on stderr: the
	// work directory could not be made, the output directory could not be
	// prepared, the sweep produced no exit status, or the result could not be
	// written. A sweep whose tiers failed exits 0: its verdicts are in the
	// result, which is what the daemon reads.
	FailureExit = 1
)

// usage is the line every refusal of the command line prints.
const usage = "usage: sweep-run --rig R --sha S [--tiers integration,race] [--jobs N] [--out DIR] [--repo DIR]"

// envJobs is the worker count the runner passes to the sweep. The sweep reads
// its own knobs from the environment it is given, so the runner sets this one
// beside the log directory and the tested commit (tiersweep.Options).
const envJobs = "TIER_SWEEP_JOBS"

// The bounds on what the runner keeps of the sweep's output. The sweep is the
// untrusted side of the boundary: a runaway or hostile line must not decide how
// much the result holds or what a reader is shown.
const (
	// maxSummaryBytes bounds one summary line in the result.
	maxSummaryBytes = 4 << 10
	// maxCaptureBytes bounds the END of the sweep's stdout the summary lines are
	// scanned out of. The summary lines come last, so a sweep that prints
	// megabytes of progress before its verdicts still has them found.
	maxCaptureBytes = 64 << 10
	// maxStderrCapture bounds the END of the sweep's stderr kept: the progress
	// lines and failure excerpts come before the complaint, so the end is the
	// part a reason is quoted from.
	maxStderrCapture = 8 << 10
	// maxStderrTail bounds the sweep's own words quoted in a RED reason.
	maxStderrTail = 512
	// maxSkipNoteBytes bounds the skip report kept in a tier's note.
	maxSkipNoteBytes = 2048
	// maxSkipLines bounds the skip report lines kept per tier; every match is counted.
	maxSkipLines = 40
	// maxSkipReasonBytes bounds a quoted skip reason as kept, quotes included.
	maxSkipReasonBytes = 120
	// maxWarnings bounds the warning lines kept for the note, and
	// maxWarningLineBytes bounds each warning line as it is collected.
	maxWarnings         = 20
	maxWarningLineBytes = 300
	// maxWarningNoteBytes bounds the joined warning note.
	maxWarningNoteBytes = 2048
	// failedLabel opens the group a summary line carries its reasons in, as
	// tiersweep.Summary writes it and the daemon reads it.
	failedLabel = " failed: "
	trialPrefix = tiersweep.Name + ": " + tiersweep.TierRace + ": integration-tagged trial: " // the race trial line on stderr
)

// sweepNoExit is what the Sweep seam and the built sweep's run return when the
// sweep produced no exit status: the process died on a signal or never started.
// Any negative value means the same thing.
const sweepNoExit = -1

// The sweep a work tree ships, and the reason a tree without one has. The runner
// takes only the tree's Go command: a tree without it is RED with noSweepReason.
const (
	// goSweepDir is the directory whose presence means the tree ships the Go
	// sweep this run builds from the tree and starts as a child process.
	goSweepDir = "cmd/tier-sweep"
	// noSweepReason is the RED reason of a tree with no Go command: nothing ran.
	noSweepReason = "no sweep command in the tree"
)

// The result's runner block. The engine that started the container is not
// observable from inside it, and the rendered run passes the container the
// rig, sha, tiers and jobs and no image reference, so the entrypoint records
// what it can see: the run happened in a container, and which image it ran is
// not claimed (the daemon's launch record names it).
const (
	runnerBackend = "container"
	runnerImage   = "unrecorded"
)

// Deps are the seams one run reads through: the clone, the sweep, the tree
// check, the clock and the filesystem. A test fills every field with a fake, so
// no run starts git or a sweep, reads the clock or writes outside t.TempDir().
type Deps struct {
	// Clone copies repo at sha into work: a transport clone of the bare repository,
	// then the sha fetched and checked out detached. A sha the repository does
	// not hold is an error naming git's own text, not a panic.
	Clone func(repo, sha, work string) error
	// Sweep runs the tiers args names, with work as the repository root. The
	// overrides reach the sweep's own option reads and the environment of every
	// child it starts; nothing else in the environment changes. It returns the
	// sweep's exit status, which is the run's verdict: a non-zero status is RED
	// whatever the summary lines say. A negative value means the sweep produced
	// no exit status (sweepNoExit), which is a run that cannot report a result.
	Sweep func(args []string, overrides map[string]string, stdout, stderr io.Writer) int
	// TreeHas reports whether the work tree at root ships rel, a path relative to
	// that root. An error means the tree could not be read, which the run reports
	// as RED rather than as a tree quietly without the sweep. The choice itself
	// reads a func(rel string) (bool, error) bound to the work directory
	// (chooseSweep), so a test answers from a table and touches no filesystem.
	TreeHas func(root, rel string) (bool, error)
	// WriteResult records a result as result.json in dir, as sweeprunner.Write.
	WriteResult func(dir string, r sweeprunner.Result) error
	// MkdirTemp creates the fallback work directory, used when the stable
	// directory under the cache claim cannot be used.
	MkdirTemp func(dir, pattern string) (string, error)
	// MkdirAll creates the output directory, the stable work directory and its
	// parents.
	MkdirAll func(path string, perm fs.FileMode) error
	// RemoveAll deletes the leftover clone before cloning and the work
	// directory after the run, whether that directory is the stable one or the
	// fallback.
	RemoveAll func(path string) error
	// Lstat reports the entry at path without following it. The stable work
	// directory's parent and the directory itself are checked with it before
	// anything is removed or created there, so a planted symlink cannot
	// redirect the run outside the claim.
	Lstat func(path string) (fs.FileInfo, error)
	// Environ is the process environment: where a flag left out takes the
	// container's value, and the paths the timings and work-directory lookups read.
	Environ []string
	// Now is the clock the result's started and finished times are read from.
	Now func() time.Time
	// Trim is the shared cache claim's trim at the end of the run. A test
	// points its Root at a t.TempDir tree, so no run trims a real cache.
	Trim *CacheTrim
}

// options is one resolved command line: the run's inputs, with the container's
// environment filling what a flag did not name.
type options struct {
	// Rig is the rig whose sweep runs, and SHA the commit it tests.
	Rig string
	SHA string
	// Tiers are the tiers to run, in the order given.
	Tiers []string
	// Jobs is how many packages the sweep tests at once.
	Jobs int
	// Out is the directory result.json and the logs are written into, and Repo
	// the rig's bare repository, read-only in the container.
	Out  string
	Repo string
}

// logDir is where the sweep writes its per-package logs: inside the output
// directory, so the daemon reads them from the same mount the result arrived in.
func (o options) logDir() string { return filepath.Join(o.Out, "logs") }

// Run runs one container sweep and returns the process's exit code: 0 whenever
// a result was written, whatever verdicts it holds, and non-zero only when the
// run could not produce one (UsageExit for a command line it cannot use,
// FailureExit for a sweep that produced no exit status or a result that could
// not be written).
func Run(args []string, stdout, stderr io.Writer, d Deps) int {
	opts, err := parseArgs(args, d.Environ)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n%s\n", name, err, usage)
		return UsageExit
	}
	now := d.Now
	if now == nil {
		now = time.Now
	}
	if err := d.MkdirAll(opts.Out, 0o755); err != nil {
		fmt.Fprintf(stderr, "%s: prepare output directory %s: %v\n", name, opts.Out, err)
		return FailureExit
	}
	// An earlier attempt of the same run can have left its result here, which a
	// run that dies before writing its own would be read as. Remove
	// it before any work starts; a result the run cannot remove must not be left
	// beside one it writes, so that failure ends the run here, before the clone
	// and with no result of its own.
	resultPath := filepath.Join(opts.Out, sweeprunner.ResultFileName)
	if err := d.RemoveAll(resultPath); err != nil {
		fmt.Fprintf(stderr, "%s: remove the earlier result %s: %v\n", name, resultPath, err)
		return FailureExit
	}
	work, err := workDirectory(d, opts, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "%s: create the work directory: %v\n", name, err)
		return FailureExit
	}
	defer removeWork(d.RemoveAll, work, stderr)

	res := sweeprunner.Result{
		Rig:     opts.Rig,
		SHA:     opts.SHA,
		Started: now(),
		Runner:  runnerRecord(),
	}
	if err := d.Clone(opts.Repo, opts.SHA, work); err != nil {
		// No tier ran, so every requested tier is RED with the reason: a run
		// that could not start must never leave a tier it did not test looking
		// GREEN.
		res.Tiers = redTiers(opts.Tiers, opts.logDir(), sanitize(err.Error(), maxSummaryBytes))
	} else {
		tiers, ok := sweepTiers(opts, work, d, stdout, stderr)
		if !ok {
			return FailureExit
		}
		res.Tiers = tiers
	}
	res.Finished = now()
	if err := d.WriteResult(opts.Out, res); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		return FailureExit
	}
	// The trim runs after the result is on disk, so a trim that fails cannot
	// keep the daemon from reading the verdicts it just measured.
	recordTrim(d.Trim, opts.logDir(), stderr)
	// The stats move runs after the trim, for the same reason: a stats file the
	// move refuses changes neither the verdicts nor the exit status.
	moveStats(d.Trim, opts.logDir(), stderr)
	return 0
}

// moveStats moves the cache program's stats from the claim the trim names into
// the run's log directory. A trim with no absolute claim root has no claim to
// move from, and recordTrim has already recorded why, so it returns without a
// second line. A move that fails is one line in cache-trim.log, or on stderr when
// that log cannot be written, and changes neither the result nor the exit status.
func moveStats(trim *CacheTrim, logDir string, stderr io.Writer) {
	if trim == nil || !filepath.IsAbs(trim.Root) {
		return
	}
	if err := moveCacheProgStats(trim.Root, logDir, os.Remove); err != nil {
		recordTrimError(logDir, err, stderr)
	}
}

// sweepTiers runs the sweep the work tree ships and returns the result's tiers:
// one per requested tier, in the requested order. ok is false when the sweep
// produced no exit status, which is a run that cannot report a result; a tier
// that did not pass is in the tiers, not in ok, because its verdict is what the
// daemon reads.
func sweepTiers(opts options, work string, d Deps, stdout, stderr io.Writer) (tiers []sweeprunner.Tier, ok bool) {
	if err := chooseSweep(d.TreeHas, work); err != nil {
		// No tier ran, so every requested tier is RED with the reason: a tree
		// with no sweep command, or one the run cannot read, must never leave a
		// tier it did not test looking GREEN.
		return redTiers(opts.Tiers, opts.logDir(), sanitize(err.Error(), maxSummaryBytes)), true
	}
	// The sweep's summary lines are echoed as it prints them, so the container's
	// log reads like a host sweep's, and captured for the result. The capture is
	// bounded and the echo is not: the sweep's whole output reaches the container
	// log, and only the copy the result is built from is capped, at its end.
	captured, sweepErrs := newTail(maxCaptureBytes), newTail(maxStderrCapture)
	// Read the trial and skip report lines from the stderr stream: the tail can drop them.
	var trialLine string
	var warnings []string
	skips, skipCount := map[string][]string{}, map[string]int{}
	errLines := &lineFeeder{feed: func(line string) {
		if trialResultRE.MatchString(line) {
			trialLine = line
		}
		if warningLineRE.MatchString(line) && len(warnings) < maxWarnings {
			warnings = append(warnings, capRunes(strings.TrimPrefix(line, tiersweep.Name+": "), maxWarningLineBytes))
		}
		if tier, kept, ok := skipNoteLine(line); ok {
			skipCount[tier]++
			if len(skips[tier]) < maxSkipLines {
				skips[tier] = append(skips[tier], kept)
			}
		}
	}}
	// The progress record is written before the sweep starts, with the first tier
	// running, and again whenever a summary line on the sweep's stdout changes it,
	// so the dashboard can name the tier running now. One goroutine
	// writes the sweep's stdout (runTiers prints each summary line in turn), so
	// the record needs no lock.
	progress := NewProgress(opts.Rig, opts.SHA, opts.Tiers)
	recordProgress(opts.Out, progress, stderr)
	lines := &lineFeeder{feed: func(line string) {
		if progress.Feed(line) {
			recordProgress(opts.Out, progress, stderr)
		}
	}}
	overrides := map[string]string{
		tiersweep.EnvLogDir: opts.logDir(),
		tiersweep.EnvTested: opts.SHA,
		envJobs:             strconv.Itoa(opts.Jobs),
		// The runner container has no town, so the sweep's packages run
		// without gt slot run; the runner holds its own reservation. The trigger
		// is off for the same reason: its state lives in a town the container
		// does not have.
		tiersweep.EnvNoSlot:  "1",
		tiersweep.EnvTrigger: "0",
	}
	// The last run's walls let the sweep order its pool and balance shards.
	// A path the claim checks refuse leaves the variable unset; the run goes on.
	if path, reason := timingsFile(d.Environ, opts.Rig, opts.Tiers); reason == "" {
		overrides[tiersweep.EnvTimings] = path
	} else {
		fmt.Fprintf(stderr, "%s: timings file unset: %s; the sweep starts in list order\n", name, reason)
	}
	code := d.Sweep(sweepArgs(work, opts.Tiers), overrides,
		io.MultiWriter(stdout, captured, lines),
		io.MultiWriter(stderr, sweepErrs, errLines))
	// A final summary line the sweep wrote without its newline is fed here, once
	// the sweep has returned and no more of its stdout can arrive.
	lines.Flush()
	errLines.Flush()
	// No exit status is no verdict: a sweep that was killed or never started did
	// not produce one, so the run reports that it could not produce a result
	// rather than recording a tier it does not know about.
	if code < 0 {
		fmt.Fprintf(stderr, "%s: the sweep did not exit (%d): it was killed or never started\n", name, code)
		return nil, false
	}
	return tiersFrom(opts.Tiers, reportOf(captured, sweepErrs, trialLine, skips, skipCount, warnings), code, opts.logDir()), true
}

// recordProgress writes the progress record into dir. A write that fails is
// printed to stderr and changes nothing else: the run's verdicts never depend on
// the progress file. writeProgress's error already names the runner,
// so it is printed as it is rather than with the runner's name in front again.
func recordProgress(dir string, p *Progress, stderr io.Writer) {
	if err := writeProgress(dir, *p); err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
	}
}

// chooseSweep picks the sweep a work tree runs: the Go command where its
// directory exists, else noSweepReason. An unwired check refuses, and a read
// error is returned rather than read as a tree without the sweep.
func chooseSweep(treeHas func(root, rel string) (bool, error), root string) error {
	if treeHas == nil {
		return fmt.Errorf("the tree check is not wired: %s", noSweepReason)
	}
	goOK, err := treeHas(root, goSweepDir)
	if err != nil {
		return err
	}
	if goOK {
		return nil
	}
	return errors.New(noSweepReason)
}

// parseArgs resolves the command line and the environment it falls back to,
// refusing a value no run can use before anything is created or started.
func parseArgs(args, env []string) (options, error) {
	opts := options{
		Rig:  envValue(env, sweeprunner.EnvRig),
		SHA:  envValue(env, sweeprunner.EnvSHA),
		Out:  sweeprunner.OutputDir,
		Repo: sweeprunner.RepoMount,
		Jobs: 1,
	}
	tiers := envValue(env, sweeprunner.EnvTiers)
	if raw := envValue(env, sweeprunner.EnvJobs); raw != "" {
		jobs, err := strconv.Atoi(raw)
		if err != nil {
			return options{}, fmt.Errorf("%s=%q: want a whole number", sweeprunner.EnvJobs, raw)
		}
		opts.Jobs = jobs
	}
	// Each flag takes its value as "--flag value" or "--flag=value"; anything
	// else on the command line is refused rather than guessed at.
	for i := 0; i < len(args); i++ {
		flag, value, hasValue := strings.Cut(args[i], "=")
		switch flag {
		case "--rig", "--sha", "--tiers", "--jobs", "--out", "--repo":
			if !hasValue {
				if i+1 == len(args) {
					return options{}, fmt.Errorf("%s needs a value", flag)
				}
				i++
				value = args[i]
			}
		default:
			return options{}, fmt.Errorf("unknown argument %q", args[i])
		}
		switch flag {
		case "--rig":
			opts.Rig = value
		case "--sha":
			opts.SHA = value
		case "--tiers":
			tiers = value
		case "--jobs":
			jobs, err := strconv.Atoi(value)
			if err != nil {
				return options{}, fmt.Errorf("--jobs %q: want a whole number", value)
			}
			opts.Jobs = jobs
		case "--out":
			opts.Out = value
		case "--repo":
			opts.Repo = value
		}
	}
	opts.Tiers = splitTiers(tiers)
	if err := opts.validate(); err != nil {
		return options{}, err
	}
	return opts, nil
}

// validate refuses what a run cannot start with. Every rule is
// sweeprunner.Spec.Validate's, so the spec the daemon renders is exactly what
// this runner starts and each rule lives in one place. The fields
// the container never receives — the image, the CPU and memory limits, the
// context and the run id — are filled with the values the result records, so
// Validate rules only what the entrypoint was given. It sets no Snapshot: the
// entrypoint runs inside the sweep's container and never renders the Kubernetes
// plan that copies the mirror, so Validate accepts a spec with none.
func (o options) validate() error {
	if o.Rig == "" {
		return fmt.Errorf("--rig is required (or %s)", sweeprunner.EnvRig)
	}
	if o.SHA == "" {
		return fmt.Errorf("--sha is required (or %s)", sweeprunner.EnvSHA)
	}
	return sweeprunner.Spec{
		Rig:      o.Rig,
		SHA:      o.SHA,
		Tiers:    o.Tiers,
		Jobs:     o.Jobs,
		OutDir:   o.Out,
		RepoDir:  o.Repo,
		Image:    runnerImage,
		CPUs:     1,
		MemoryGB: 2,
		Context:  runnerBackend,
		RunID:    runnerBackend,
	}.Validate()
}

// splitTiers reads the comma-separated tier list. A list naming none runs the
// two a tier-sweep command line naming none runs, which is what the rendered
// container always names (sweeprunner.TiersOrDefault).
func splitTiers(list string) []string {
	var tiers []string
	for _, tier := range strings.Split(list, ",") {
		if tier = strings.TrimSpace(tier); tier != "" {
			tiers = append(tiers, tier)
		}
	}
	if len(tiers) == 0 {
		return []string{tiersweep.TierIntegration, tiersweep.TierRace}
	}
	return tiers
}

// sweepArgs is the sweep's command line: the work tree as its root, then the
// tiers in the order the run was asked for.
func sweepArgs(work string, tiers []string) []string {
	return append([]string{"--root", work}, tiers...)
}

// sweepReport is what a run holds of the sweep's output: the end of each stream,
// and the note naming what was dropped from their heads.
type sweepReport struct {
	// stdout is the kept end of the sweep's summary stream, stderr the kept end
	// of its progress and complaints.
	stdout string
	stderr string
	// dropped is the note a result carries when the runner had to discard
	// output, and empty when it kept everything the sweep printed.
	dropped string
	trial   string // the last race trial line on stderr, or empty
	// skips holds each tier's kept skip report lines; skipCount counts every
	// matching line, kept or not.
	skips     map[string][]string
	skipCount map[string]int
	// warnings are the kept sweep warning lines, in arrival order; the first
	// requested tier's note carries them.
	warnings []string
}

// reportOf reads the captures back once the sweep has exited. What the sweep
// printed beyond the caps is gone, and a run that lost part of its evidence says
// so in the result rather than reading as if it saw everything. skips and
// skipCount are the per-tier skip report from the stderr feeder, with their counts.
func reportOf(stdout, stderrTail *tail, trial string, skips map[string][]string, skipCount map[string]int, warnings []string) sweepReport {
	rep := sweepReport{stdout: stdout.text(), stderr: stderrTail.text(), trial: trial, skips: skips, skipCount: skipCount, warnings: warnings}
	if dropped := stdout.dropped + stderrTail.dropped; dropped > 0 {
		rep.dropped = fmt.Sprintf("output truncated: %d bytes dropped from the head", dropped)
	}
	return rep
}

// tiersFrom turns the sweep's output into the result's tiers: one entry per
// requested tier, in the requested order.
//
// The sweep's exit status is the verdict, and a summary line only supplies the
// counts and the names. A non-zero status with a GREEN line is RED,
// with the contradiction recorded; a tier with no line — the sweep never
// reached it, or refused its arguments — is RED with the status and the tail of
// the sweep's own complaint, because a tier that did not run is not a tier that
// passed.
func tiersFrom(tiers []string, rep sweepReport, code int, logDir string) []sweeprunner.Tier {
	// The log group is part of the line's cap. The notes live in Tier.Note: the
	// daemon splits the line's failed: group on spaces.
	group := " (logs " + logDir + ")"
	room := maxSummaryBytes - len(group)
	if room < 1 {
		room = 1
	}
	lines := make(map[string]string, len(tiers))
	for _, raw := range strings.Split(rep.stdout, "\n") {
		line := sanitize(raw, maxSummaryBytes)
		tier, ok := summaryTier(line)
		if !ok {
			continue
		}
		lines[tier] = withLogDir(capRunes(line, room), logDir)
	}
	reason := fmt.Sprintf("no summary line (exit %d)", code)
	if tail := tailOf(rep.stderr); tail != "" {
		reason += ": " + tail
	}
	// A non-zero exit is the sweep saying a tier failed. When a summary line
	// already says RED for some tier, the exit is explained and every GREEN tier
	// beside it stays GREEN: the sweep ran those and they passed. Only when the
	// sweep exited non-zero and NO line says RED is there a contradiction no tier
	// can be blamed for, and then every tier that reported GREEN is turned RED,
	// each with the contradiction recorded in its note.
	anyRed := false
	for tier, line := range lines {
		if lineIsRed(line, tier) {
			anyRed = true
		}
	}
	out := make([]sweeprunner.Tier, 0, len(tiers))
	for i, tier := range tiers {
		line, ok := lines[tier]
		// Every tier of a run that lost output carries the dropped-output note.
		note := rep.dropped
		switch {
		case !ok:
			line = generated(tier, logDir, reason, maxSummaryBytes)
		case code != 0 && !anyRed:
			var contradiction string
			line, contradiction = redOnFailure(line, tier, code)
			note = joinNotes(note, contradiction)
		}
		if tier == tiersweep.TierRace && rep.trial != "" {
			note = joinNotes(note, sanitize(rep.trial, maxSummaryBytes))
		}
		if part := skipNote(rep.skips[tier], rep.skipCount[tier]); part != "" {
			note = joinNotes(note, part)
		}
		if i == 0 && len(rep.warnings) > 0 {
			note = joinNotes(note, "warnings: "+sanitize(strings.Join(rep.warnings, "; "), maxWarningNoteBytes))
		}
		out = append(out, sweeprunner.Tier{Tier: tier, Summary: withinCap(line), Note: note})
	}
	return out
}

// joinNotes joins the notes one tier carries, leaving an absent note out.
func joinNotes(a, b string) string {
	if a == "" || b == "" {
		return a + b
	}
	return a + "; " + b
}

// trialResultRE matches the race trial's result line, the only line of the
// trial's stderr output the race tier's note carries: the not-due line and a
// stamp warning are not results.
var trialResultRE = regexp.MustCompile(`^` + regexp.QuoteMeta(trialPrefix) + `[0-9]+s, peak memory `)

// warningLineRE matches a sweep warning at column 0: a line saying the sweep
// ran degraded (a missing built gt, resume off, a failed cleanup, the race
// trial switched off). Progress lines and the trial's result line do not match.
var warningLineRE = regexp.MustCompile(`^` + tiersweep.Name + `: (build gt: |resume: |prune |remove |timings: |log directory cleanup skipped: |[a-z-]+: engine events: |[a-z-]+: shard plan: |race: trial: |race: read |race: \S+: unknown line |race: integration-tagged trial: (read|parse|write) stamp )`)

// skipLineRE matches one skip report line at column 0: the count-only forms
// whole, and the quoted-reason form up to test(s). Near misses do not match.
var skipLineRE = regexp.MustCompile(`^` + tiersweep.Name + `: (` + tiersweep.TierDocker + `|` +
	tiersweep.TierIntegration + `|` + tiersweep.TierRace + `): ` +
	`(?:(0 test\(s\) skipped in all)|` +
	`([0-9]+ more skip reason\(s\) not listed)|` +
	`skipped ("(?:[^"\\]|\\.)*")(: [0-9]+ test\(s\)): .+)$`)

// skipNoteLine returns the tier a skip report line belongs to and the text the
// result keeps of it. A docker-tier line belongs to the integration tier and is
// kept with a docker: prefix. Any other stderr line is not a skip report line.
func skipNoteLine(line string) (tier, kept string, ok bool) {
	m := skipLineRE.FindStringSubmatch(line)
	if m == nil {
		return "", "", false
	}
	tier, kept = m[1], m[2]+m[3]
	if m[4] != "" {
		kept = "skipped " + skipReason(m[4]) + m[5]
	}
	if tier == tiersweep.TierDocker {
		return tiersweep.TierIntegration, "docker: " + kept, true
	}
	return tier, kept, true
}

// skipReason returns a quoted skip reason as the result keeps it: one over
// maxSkipReasonBytes is cut to 116 bytes and closed with `..."`.
func skipReason(quoted string) string {
	if len(quoted) <= maxSkipReasonBytes {
		return quoted
	}
	return capRunes(quoted, maxSkipReasonBytes-4) + `..."`
}

// skipNote is a tier's skip report part: the largest run of its kept lines, in
// arrival order, that with the "; and K more" suffix fits maxSkipNoteBytes.
// Empty when the tier printed no match.
func skipNote(lines []string, total int) string {
	best := ""
	var shown []string
	for k, line := range lines {
		shown = append(shown, sanitize(line, maxSkipNoteBytes))
		part := strings.Join(shown, "; ")
		if k+1 < total {
			part += fmt.Sprintf("; and %d more", total-k-1)
		}
		if len(part) <= maxSkipNoteBytes {
			best = part
		}
	}
	return best
}

// redTiers is every requested tier RED for reason: the run could not start, so
// nothing was tested. The line is the sweep's own format, which the daemon
// parses byte for byte, with the reason standing in for the unit the sweep
// would have named.
func redTiers(tiers []string, logDir, reason string) []sweeprunner.Tier {
	out := make([]sweeprunner.Tier, 0, len(tiers))
	for _, tier := range tiers {
		out = append(out, sweeprunner.Tier{Tier: tier, Summary: generated(tier, logDir, reason, maxSummaryBytes)})
	}
	return out
}

// generated is a RED summary line the runner writes itself: one failing unit
// named by reason, in the sweep's own format, with the whole line bounded at
// budget bytes so its log group and duration are never the part cut off.
func generated(tier, logDir, reason string, budget int) string {
	// The line's fixed parts, then what the reason may take of the rest.
	bare, _ := tiersweep.Summary(tier, logDir, 0, 1, 0, "", 0)
	room := budget - len(bare) - len(failedLabel)
	if room < 1 {
		room = 1
	}
	line, _ := tiersweep.Summary(tier, logDir, 0, 1, 0, capRunes(sanitize(reason, room), room), 0)
	return capRunes(line, budget)
}

// withLogDir replaces a summary line's "(logs ...)" group with logDir, or adds
// one where the daemon's parser reads it: before the " in <duration>" suffix,
// or at the end when the line names no duration. The sweep names a path there,
// and the daemon later opens or deletes what the line names, so the path comes
// from the runner and never from the sweep's text.
func withLogDir(line, logDir string) string {
	group := " (logs " + logDir + ")"
	if i := strings.Index(line, " (logs "); i >= 0 {
		if j := strings.Index(line[i:], ")"); j >= 0 {
			return line[:i] + group + line[i+j+1:]
		}
	}
	if i := strings.LastIndex(line, " in "); i >= 0 {
		return line[:i] + group + line[i:]
	}
	return line + group
}

// withinCap caps a summary line at maxSummaryBytes, keeping its log group whole.
func withinCap(line string) string {
	if len(line) <= maxSummaryBytes {
		return line
	}
	i := strings.Index(line, " (logs ")
	if i < 0 {
		return capRunes(line, maxSummaryBytes)
	}
	tail := line[i:]
	room := maxSummaryBytes - len(tail)
	if room < 1 {
		return capRunes(line, maxSummaryBytes)
	}
	return capRunes(line[:i], room) + tail
}

// lineIsRed reports whether a tier's summary line carries the RED verdict.
func lineIsRed(line, tier string) bool {
	rest, ok := strings.CutPrefix(line, tiersweep.Name+": "+tier+" ")
	return ok && strings.HasPrefix(rest, "RED")
}

// redOnFailure turns a tier's GREEN line RED when the sweep exited non-zero and
// returns the contradiction for the tier's note, or an empty note otherwise. The
// counts and failed names stay as printed: it is not a failed unit.
func redOnFailure(line, tier string, code int) (string, string) {
	prefix := tiersweep.Name + ": " + tier + " "
	rest, ok := strings.CutPrefix(line, prefix)
	if !ok || !strings.HasPrefix(rest, "GREEN") {
		return line, ""
	}
	return prefix + "RED" + strings.TrimPrefix(rest, "GREEN"),
		fmt.Sprintf("sweep exited %d beside a GREEN summary line", code)
}

// tailOf is the end of the sweep's stderr as one short line: what a reader
// needs when the sweep said nothing that parses. A sweep's own complaint comes
// after whatever progress it printed, so the end is the part worth keeping.
func tailOf(text string) string {
	if len(text) > maxStderrTail {
		text = text[len(text)-maxStderrTail:]
	}
	return sanitize(text, maxStderrTail)
}

// summaryTier reports the tier a sweep summary line names. A line needs the
// tier and a verdict: the sweep has printed half a line when it was cut, and
// that is not a summary a result can hold.
func summaryTier(line string) (string, bool) {
	rest, ok := strings.CutPrefix(line, tiersweep.Name+": ")
	if !ok {
		return "", false
	}
	fields := strings.Fields(rest)
	if len(fields) < 2 {
		return "", false
	}
	if fields[1] != "GREEN" && fields[1] != "RED" {
		return "", false
	}
	return fields[0], true
}

// runnerRecord is the result's runner block: what this entrypoint can observe
// of the engine it runs under.
func runnerRecord() sweeprunner.Runner {
	return sweeprunner.Runner{
		Backend: runnerBackend,
		Image:   runnerImage,
		// Go 1.26 resolves GOMAXPROCS from the container's CPU limit, so this is
		// the share the run was given rather than the host's core count.
		CPUs: runtime.GOMAXPROCS(0),
	}
}

// workDirectory returns the directory the clone lands in. It prefers the stable
// directory under the cache claim, so later sweeps of the same rig and tiers
// hit the Go build cache, and falls back to a temporary directory, with one
// stderr line, whenever that path cannot be used safely: a run never fails
// because the saving was lost.
func workDirectory(d Deps, opts options, stderr io.Writer) (string, error) {
	path, reason := stableWorkDir(d.Environ, opts.Rig, opts.Tiers)
	if reason == "" {
		if d.Lstat == nil || d.MkdirAll == nil || d.RemoveAll == nil {
			reason = "the filesystem seams are not wired"
		} else {
			reason = claimDirRefusal(d.Lstat, path)
		}
	}
	if reason == "" {
		// The clone needs an empty directory, and a leftover clone from an
		// earlier run must not leak into this one.
		if err := d.RemoveAll(path); err != nil {
			reason = fmt.Sprintf("remove the leftover clone at %s: %v", path, err)
		} else if err := d.MkdirAll(path, 0o755); err != nil {
			reason = fmt.Sprintf("create %s: %v", path, err)
		} else {
			return path, nil
		}
	}
	fmt.Fprintf(stderr, "%s: using a temporary work directory: %s; the build-cache saving is lost for this run\n", name, reason)
	if d.MkdirTemp == nil {
		return "", errors.New("the filesystem seams are not wired")
	}
	return d.MkdirTemp("", name+".")
}

// claimPath derives path under the cache claim from GOCACHE and states why it
// cannot be used, or "" when it can. The leaf holds the rig and tiers, and the
// checks refuse a path that would escape the claim.
func claimPath(env []string, rig string, tiers []string, leaf string) (string, string) {
	cache := envValue(env, "GOCACHE")
	if cache == "" {
		return "", "GOCACHE is empty"
	}
	if !filepath.IsAbs(cache) {
		return "", fmt.Sprintf("GOCACHE %q is not absolute", cache)
	}
	if reason := elementRefusal("rig", rig); reason != "" {
		return "", reason
	}
	for _, tier := range tiers {
		if reason := elementRefusal("tier", tier); reason != "" {
			return "", reason
		}
	}
	return filepath.Join(filepath.Dir(cache), leaf), ""
}

// stableWorkDir is the work directory under the cache claim, named for the rig
// and tiers; the daemon's busy alert keeps one sweep per rig running.
func stableWorkDir(env []string, rig string, tiers []string) (string, string) {
	return claimPath(env, rig, tiers, filepath.Join("work", rig+"-"+strings.Join(tiers, "+")))
}

// timingsFile is the file a run replaces with its timings lines, named for the
// rig and tiers so runs of different tier sets keep separate files.
func timingsFile(env []string, rig string, tiers []string) (string, string) {
	return claimPath(env, rig, tiers, "timings-"+rig+"-"+strings.Join(tiers, "+")+".jsonl")
}

// elementRefusal states why value cannot be one path element under the claim,
// or "" when it can. It runs before the path is built, so a value that would
// escape the claim (../x, a/b, an absolute path) never reaches a removal.
func elementRefusal(field, value string) string {
	ok := value != "" && value != "." && value != ".." &&
		!strings.ContainsRune(value, filepath.Separator) &&
		!strings.ContainsRune(value, 0) &&
		value == filepath.Base(value)
	if ok {
		return ""
	}
	return fmt.Sprintf("%s %q is not a single path element", field, value)
}

// claimDirRefusal states why path cannot be the stable work directory, or ""
// when it can. The work parent and the directory itself are Lstat'd before
// anything is removed or created, because an existing symlink or non-directory
// there could redirect the removal outside the claim. The window between this
// check and the removal that follows is a known limit: a path swapped in it is
// not caught.
func claimDirRefusal(lstat func(string) (fs.FileInfo, error), path string) string {
	for _, p := range []string{filepath.Dir(path), path} {
		info, err := lstat(p)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return fmt.Sprintf("read %s: %v", p, err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Sprintf("%s is a symlink", p)
		}
		if !info.IsDir() {
			return fmt.Sprintf("%s is not a directory", p)
		}
	}
	return ""
}

// removeWork deletes the clone the run worked in. The result and the logs are
// in the output directory, so the work tree is scratch; a removal that fails is
// one stderr line and changes no verdict, as a sweep's log cleanup is.
func removeWork(removeAll func(string) error, work string, stderr io.Writer) {
	if removeAll == nil {
		return
	}
	if err := removeAll(work); err != nil {
		fmt.Fprintf(stderr, "%s: remove the work directory %s: %v (the result stands)\n", name, work, err)
	}
}

// gitRunner runs one git command in dir and returns its exit code and output,
// as runGit does. A test substitutes a fake, so the unit tier starts no process.
type gitRunner func(dir string, args ...string) (int, string)

// gitClone makes the tree the sweep runs in. The unit tier runs no subprocess,
// so its tests drive cloneWith through an injected runner; the real command is
// exercised by the integration tier (clone_integration_test.go).
func gitClone(repo, sha, work string) error { return cloneWith(runGit, repo, sha, work) }

// fullSHAPattern is a git object name as git prints it in full: 40 lower-case hex
// digits (SHA-1) or 64 (SHA-256).
var fullSHAPattern = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// cloneWith is gitClone over a runner: the bare repository cloned over git's
// transport (--no-local), which copies only the objects of refs/heads/* and tags,
// then the sha fetched from origin by name and checked out detached, so the commit
// comes from origin whichever ref holds it: the clone takes no refs/remotes/* as
// refs.
//
// The clone's origin/main is the bare repository's refs/heads/main, which need not be
// the swept commit (the repository keeps landed main elsewhere), so the last step names
// the swept commit as origin/main in the work tree. The clone's local main branch stays.
//
// The mount can be owned by another user, and git refuses to read a repository it
// does not trust. The exception has to reach the git upload-pack process the
// transport clone starts to read it: a command-line "-c safe.directory" on the clone
// does not reach that process and the clone still fails, so the exception rides the
// upload-pack command itself, for this one path. The fetch starts the same process,
// so it carries the same exception.
func cloneWith(run gitRunner, repo, sha, work string) error {
	if !fullSHAPattern.MatchString(sha) {
		return fmt.Errorf("sha %q is not 40 or 64 lower-case hex digits", sha)
	}
	if code, out := run("", cloneArgs(repo, work)...); code != 0 {
		return fmt.Errorf("git clone %s: %s", repo, out)
	}
	if code, out := run(work, "fetch", "--upload-pack", uploadPackCommand(repo), "origin", "--", sha); code != 0 {
		return fmt.Errorf("git fetch %s: %s", sha, out)
	}
	if code, out := run(work, "checkout", "--detach", sha); code != 0 {
		return fmt.Errorf("git checkout %s: %s", sha, out)
	}
	if code, out := run(work, "update-ref", "refs/remotes/origin/main", sha); code != 0 {
		return fmt.Errorf("git update-ref %s: %s", sha, out)
	}
	return nil
}

// cloneArgs is the git clone cloneWith runs: the transport, so the clone holds only
// what refs/heads/* and tags reach, and the upload-pack exception for repo.
func cloneArgs(repo, work string) []string {
	return []string{"clone", "--no-local", "--upload-pack", uploadPackCommand(repo), repo, work}
}

// uploadPackCommand is the command git runs to read repo, with repo trusted for
// that process only. Git hands the command to a shell, so the path is quoted.
func uploadPackCommand(repo string) string {
	return "git -c safe.directory=" + shellQuote(repo) + " upload-pack"
}

// shellQuote wraps s in single quotes for a POSIX shell, closing and reopening
// the quotes around each single quote s holds.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// runGit runs one git command in dir and returns its exit code and its output
// as one line, which is what a result can hold.
func runGit(dir string, args ...string) (int, string) {
	cmd := exec.Command("git", args...) //nolint:gosec // G204: the program is the constant git, and the arguments are this file's own repo, sha and work paths
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err == nil {
		return 0, oneLine(string(out))
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), oneLine(string(out))
	}
	// git could not be started at all: the shell's code for a command it cannot
	// find, so the run reads as a failure rather than a pass.
	return 127, oneLine(err.Error())
}

// treeHas answers whether the work tree at work ships rel itself: every
// component from the root down is there and none of them is a symbolic link.
// The tree is a clone of the rig's repository, so what it holds is content the
// run did not write, and a link can point anywhere outside the clone; a path
// reached through one is not the entry the tree ships, and the run does not
// start it as the sweep. A component that is not there is false; any other
// error is returned, so a tree the run cannot read is never taken for a tree
// without the sweep.
func treeHas(work, rel string) (bool, error) {
	path := work
	var seen []string
	for _, name := range strings.Split(rel, "/") {
		path = filepath.Join(path, name)
		seen = append(seen, name)
		info, err := os.Lstat(path) //nolint:gosec // G304: rel is one of this file's constants and work is the directory the run made
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return false, fmt.Errorf("%s in the work tree is a symbolic link", strings.Join(seen, "/"))
		}
	}
	return true, nil
}

// runScript runs one program in dir with the environment the run built and its
// output streaming into the writers the Go sweep gets. The tree sweep starts its
// built command with it.
func runScript(program string, args []string, dir string, env []string, stdout, stderr io.Writer) int {
	cmd := exec.Command(program, args...) //nolint:gosec // G204: the program is the sweep binary this run built into a temporary directory, and the arguments are the run's own
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exitErr):
		return exitErr.ExitCode()
	}
	// The script could not be started at all: no status, so no verdict.
	return sweepNoExit
}

// environWith returns base with the overrides appended, in a fixed order, so the
// environment a sweep's children see does not depend on map iteration order.
func environWith(base []string, overrides map[string]string) []string {
	env := append([]string(nil), base...)
	names := make([]string, 0, len(overrides))
	for key := range overrides {
		names = append(names, key)
	}
	sort.Strings(names)
	for _, key := range names {
		env = append(env, key+"="+overrides[key])
	}
	return env
}

// envValue reads key from an environment slice, as os.Getenv reads the process.
// An empty value means the key is unset, so its default applies.
func envValue(env []string, key string) string {
	prefix := key + "="
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, prefix); ok {
			return value
		}
	}
	return ""
}

// oneLine is text as one summary line can hold it: control characters read as
// spaces, runs of whitespace as one space. A multi-line git error then fits the
// line the daemon parses and cannot pass itself off as a second line.
func oneLine(text string) string {
	clean := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
	return strings.Join(strings.Fields(clean), " ")
}

// ansiRE matches the escape sequences a terminal colors text with: a CSI
// sequence (ESC [ parameters final) and a two-character escape. They carry no
// meaning into a result and would only be quoted back at a reader.
var ansiRE = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b[@-Z\\\\^_]")

// sanitize makes text of unknown provenance safe to store: ANSI escapes
// removed, invalid UTF-8 replaced, control characters read as spaces, runs of
// whitespace collapsed, and the whole cut to max bytes without splitting a
// character. The sweep is the untrusted side of the boundary, so nothing it
// prints reaches a result unchanged.
func sanitize(text string, max int) string {
	text = ansiRE.ReplaceAllString(text, "")
	text = strings.ToValidUTF8(text, "�")
	return capRunes(oneLine(text), max)
}

// capRunes cuts text to at most max bytes without splitting a rune.
func capRunes(text string, max int) string {
	if len(text) <= max {
		return text
	}
	cut := text[:max]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return strings.TrimRight(cut, " ")
}

// tail is a bounded copy of the END of a stream the sweep writes: once max bytes
// are held, each write drops the oldest bytes and counts them. The verdicts and
// the complaint come last, so the end is the part a result is built from; the
// writer it is paired with (the process's own stdout or stderr) still receives
// the whole stream, and Write always reports every byte as written.
type tail struct {
	keep    []byte
	max     int
	dropped int64
}

func newTail(max int) *tail { return &tail{max: max} }

// Write keeps the end of what has been written and accepts the rest.
func (t *tail) Write(p []byte) (int, error) {
	t.keep = append(t.keep, p...)
	if over := len(t.keep) - t.max; over > 0 {
		t.keep = t.keep[over:]
		t.dropped += int64(over)
	}
	return len(p), nil
}

// text is the tail as a string. When bytes were dropped the head was cut
// mid-line, so the first line is a fragment of a line the sweep printed and is
// left out: a summary line is read from its start.
func (t *tail) text() string {
	if t.dropped == 0 {
		return string(t.keep)
	}
	if i := bytes.IndexByte(t.keep, '\n'); i >= 0 {
		return string(t.keep[i+1:])
	}
	return ""
}
