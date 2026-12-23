package metrics

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// The daily analysis: one run a day runs the extract, joins the landings to the
// snapshots and the peaks, runs the mango stage over the targets when the box
// search is set, and publishes the panel the dashboard reads. The stamp is
// written last, so a run that fails anywhere leaves the last good panel and
// stamp in place and the next run retries.

const (
	// DailyEvery is the interval a daily run's period covers: DuePeriod names
	// the period by it. A run is due once its stamp is DailyDueAfter old.
	DailyEvery = 24 * time.Hour
	// DailyDueAfter is when the daily run is due, one hourly tick before it is
	// 24h old: the plugin ticks hourly and the stamp is written when a run
	// finishes, so due at 24h would slip one tick a day; due one tick early
	// keeps the hour fixed while the run takes less than an hour.
	DailyDueAfter = DailyEvery - time.Hour
	// JoinMaxAge is how old a snapshot may be and still be the one in force
	// for a landing: two hourly snapshots, so one skipped hour still joins.
	JoinMaxAge = 90 * time.Minute
)

// mangoModuleDir is the archive directory holding mango's go.mod: the module
// sits in go-api/, not at the archive root.
const mangoModuleDir = "go-api"

// mangoBuildTarget is the CLI's package, relative to the module directory.
const mangoBuildTarget = "./cmd/mango"

// The analysis's own files, under <town>/.runtime/metrics.
const (
	analysisDirName = "latest"
	panelName       = "panel.json"
	joinedName      = "landings.joined.csv"
	beadChangesName = "bead-changes.csv"
	beadTableName   = "bead-table.csv"
	stampName       = "stamp"
	docsName        = "docs"
	mangoShaName    = "mango.sha"
	landingsName    = "landings.csv"
	sidecarName     = "landings.sidecar.json"

	landingsScrubbedName = "landings.scrubbed.csv"
)

// Due reports whether the analysis is due: a zero stamp, a stamp at least every
// old, and a future stamp are all due. A future stamp is due rather than fresh
// because a clock set back would otherwise wedge the daily run until the clock
// caught up again.
func Due(stamp, now time.Time, every time.Duration) bool {
	if stamp.IsZero() || every <= 0 {
		return true
	}
	if stamp.After(now) {
		return true
	}
	return now.Sub(stamp) >= every
}

// DuePeriod names the period a due run covers: the interval of every that
// contains now, counted from the last run's stamp, named by the time it starts.
func DuePeriod(stamp, now time.Time, every time.Duration) string {
	if every <= 0 {
		// No interval to share, so the call's own time is its whole period.
		return now.UTC().Format(time.RFC3339)
	}
	if stamp.IsZero() {
		// No run yet, so the intervals count from the zero time, which makes them
		// the UTC days. Counting them with a Sub would overflow time.Duration;
		// Truncate rounds down by the same measure.
		return now.UTC().Truncate(every).Format(time.RFC3339)
	}
	elapsed := now.Sub(stamp)
	periods := elapsed / every
	// Division truncates toward zero, which rounds the wrong way for a time
	// before the stamp; floor there so a period always starts at or before now.
	if elapsed < 0 && periods*every != elapsed {
		periods--
	}
	return stamp.Add(periods * every).UTC().Format(time.RFC3339)
}

// NeedRebuild reports whether the mango binary has to be rebuilt for head:
// always when no build is recorded, and whenever the recorded head differs.
func NeedRebuild(built, head string) bool {
	return built != head
}

// AnalysisOptions is what the daily analysis reaches outside its Env: the
// extract, the mango repository, and where its binary goes.
type AnalysisOptions struct {
	// Home is the home directory the in-process extract joins its town and docs
	// defaults to; empty is the process's own.
	Home string
	// Extract runs the extract over town, writing its docs into docsDir, and
	// returns the day directory it wrote. Nil is the in-process extract, whose
	// git and bd commands run through Env.RunDir.
	Extract func(ctx context.Context, town, docsDir string) (string, error)
	// MangoGitDir is the bare repository whose origin/main is built.
	MangoGitDir string
	// MangoBin is the binary the mango stage runs; <MangoBin>.sha records the
	// head it was built from.
	MangoBin string
	// BuildModuleDir is the archive directory holding mango's go.mod; empty is
	// mangoModuleDir.
	BuildModuleDir string
	// BuildTarget is the package go build compiles inside BuildModuleDir; empty
	// is mangoBuildTarget.
	BuildTarget string
	// BoxSearch, when set, rebuilds mango from MangoGitDir's origin/main before
	// the mango stage (ensureMango) and runs the stage over the targets. Zero
	// means off: no git archive, no go build and no mango command run, and the
	// panel's targets is an empty list. The operator parked the box search as a
	// quarterly offline re-run (gt-3w21le, gt-maf1kh).
	BoxSearch bool
	// LookPath finds go on PATH: the build runs only when it is found, so a
	// daemon image with no toolchain uses the binary it carries. Nil is the
	// host's PATH.
	LookPath func(string) (string, error)
	// Every is the stamp's interval; zero is DailyEvery.
	Every time.Duration
	// DueAfter is how old the stamp must be for the run to be due; zero is
	// Every minus one hour, or Every when Every is an hour or less, which is
	// DailyDueAfter for the default Every.
	DueAfter time.Duration
	// MaxAge is the oldest snapshot the join accepts; zero is JoinMaxAge.
	MaxAge time.Duration
	// Reportf takes the notes a run does not fail on: a file it skipped and the
	// panel's trend or events it could not draw. Nil writes them to the process
	// log.
	Reportf func(format string, args ...any)
	// ArchiveDir returns the history archive's directory, the one the daemon
	// writes its dated events files into, for the bead-change table. Empty means
	// the archive is off. A nil resolver is a wiring error the table reports.
	ArchiveDir func() (string, error)
	// ArchiveFS builds the filesystem the archive is read from, over the
	// directory ArchiveDir returned: one read serves the shape columns and the
	// bead-change table. Nil is os.DirFS.
	ArchiveFS func(root string) fs.FS
	// BeforeRun, when set, is called once the run is known to be due, before its
	// first step, with the name of the period the run covers (DuePeriod), so a
	// caller can do its once-a-period work on the same due decision the analysis
	// makes. It cannot fail the run: a caller reports its own failures.
	BeforeRun func(ctx context.Context, period string)
	// BdGateway is the gateway check the in-process extract runs before it reads
	// the town. It is required when Extract is nil: nil refuses the run, and
	// BdGatewayNone is the explicit opt-out. Ignored when Extract is set.
	BdGateway BdGatewayCheck
	// EraCuts reads the runtime-era cuts the split and the panel's marks are
	// made under; nil is readEraCuts. readEraCuts answers from the backfill
	// constants for every town, so a town without a cut needs its own reader.
	EraCuts func(Env) EraCuts
	// WithinLastEra, when set, cuts the search's split with SplitWithinLastEra
	// rather than SplitByEra, so train and holdout both come from the last
	// runtime era.
	WithinLastEra bool
	// UnderMinutes, when positive, hands the split only the landings whose
	// sp_minutes is below it. The joined table and the panel's other figures keep
	// every landing; zero keeps every landing in the split too.
	UnderMinutes float64
	// CorpusPublishers lists the corpus tables RunAnalysis publishes, in order,
	// after the landings table and before the stamp. Nil is corpusPublishers.
	CorpusPublishers func() []corpusPublisher
}

// withDefaults fills the zero fields with the daily run's values.
func (o AnalysisOptions) withDefaults() AnalysisOptions {
	if o.BuildModuleDir == "" {
		o.BuildModuleDir = mangoModuleDir
	}
	if o.BuildTarget == "" {
		o.BuildTarget = mangoBuildTarget
	}
	if o.LookPath == nil {
		o.LookPath = exec.LookPath
	}
	if o.Every == 0 {
		o.Every = DailyEvery
	}
	if o.DueAfter == 0 {
		// One hourly tick before Every, so the run keeps its hour; an hour or
		// less leaves no tick to wait for, so it is due at Every.
		o.DueAfter = o.Every
		if o.Every > time.Hour {
			o.DueAfter = o.Every - time.Hour
		}
	}
	if o.MaxAge == 0 {
		o.MaxAge = JoinMaxAge
	}
	if o.ArchiveFS == nil {
		o.ArchiveFS = os.DirFS
	}
	if o.Reportf == nil {
		o.Reportf = log.Printf
	}
	if o.EraCuts == nil {
		o.EraCuts = readEraCuts
	}
	if o.CorpusPublishers == nil {
		o.CorpusPublishers = corpusPublishers
	}
	return o
}

// AnalysisDir is the directory the daily analysis publishes into,
// <town>/.runtime/metrics/latest, where a caller keeping a stamp for the same
// due period puts it beside the analysis's own.
func AnalysisDir(town string) string {
	return filepath.Join(town, ".runtime", "metrics", analysisDirName)
}

// AnalysisResult is one run of the daily analysis: whether it was due, where it
// published, where it extracted, how many landings it read, and the panel it
// published.
type AnalysisResult struct {
	// DayDir is the directory the extract wrote the day's tables into, so a
	// caller can read the footer beside them. It is empty on a run that was not
	// due, where no extract ran (gt-t9ll9c).
	DayDir   string
	Ran      bool
	Dir      string
	Landings int
	Panel    Panel
	// SnapshotsSkipped is how many snapshots had a ts that does not parse, so
	// the join could not place them.
	SnapshotsSkipped int
	// PeaksSkipped names the peak files the join could not read, so the receipt
	// names the loss rather than leaving it to the report log.
	PeaksSkipped []string
	// BeadChangesDropped is every archive row the bead-change table refused or
	// did not count again because its event id was already counted. The run
	// reports the number on its log line; the items are kept here.
	BeadChangesDropped []DroppedItem
}

// errNoAnalysisBdGatewayDecision refuses an AnalysisOptions whose in-process
// extract leaves BdGateway unset: a decision the caller makes, not a silent skip.
var errNoAnalysisBdGatewayDecision = errors.New("analysis: AnalysisOptions.BdGateway is unset for the in-process extract; pass a check or BdGatewayNone")

// analysisPhases times the daily analysis's phases on Env's clock and reports
// each one when it ends, failed or not, so a slow hour names the phase that
// spent its time (gt-a8jgci). The end of one phase is the start of the next, so
// the lines partition the analysis rather than overlap.
type analysisPhases struct {
	now     func() time.Time
	reportf func(format string, args ...any)
	start   time.Time
}

// newAnalysisPhases starts the first phase's clock. RunAnalysis calls it after
// it refuses a nil Env.Now, after the box search's ensureMango when BoxSearch is
// set, and after the docs directory, so a first run's mango build and setup stay
// out of the extract's line.
func newAnalysisPhases(env Env, reportf func(format string, args ...any)) *analysisPhases {
	return &analysisPhases{now: env.Now, reportf: reportf, start: env.Now()}
}

// end reports the phase that just finished and starts the next one's clock.
func (p *analysisPhases) end(phase string) {
	at := p.now()
	p.reportf("analyse: %s took %s", phase, at.Sub(p.start).Round(time.Millisecond))
	p.start = at
}

// RunAnalysis runs the daily analysis when its stamp is older than DueAfter, and
// publishes panel.json, the joined landings and the stamp into
// <town>/.runtime/metrics/latest. A run that is not due returns Ran false and
// no error. It rebuilds mango (ensureMango) and runs the mango stage only when
// AnalysisOptions.BoxSearch is set; otherwise no mango command runs and the
// panel's targets is an empty list.
//
// A failed step returns its error with the old panel.json and the old stamp
// still in place, so the failure costs the next run's retry rather than a day
// of a stale panel with a fresh stamp beside it. The panel's trend and events
// are not steps: an input the run cannot use costs that list and goes on the
// report line, so the day's panel still publishes.
func RunAnalysis(ctx context.Context, env Env, opts AnalysisOptions) (AnalysisResult, error) {
	o := opts.withDefaults()
	dir := AnalysisDir(env.Town)
	res := AnalysisResult{Dir: dir}
	switch {
	case o.MangoGitDir == "":
		return res, errors.New("analysis: AnalysisOptions.MangoGitDir is unset, so mango cannot be built")
	case o.MangoBin == "":
		return res, errors.New("analysis: AnalysisOptions.MangoBin is unset, so mango cannot be run")
	case o.Extract == nil && o.BdGateway == nil:
		return res, errNoAnalysisBdGatewayDecision
	case env.Now == nil:
		return res, errors.New("analysis: Env.Now is unset")
	case env.ReadFile == nil:
		return res, errors.New("analysis: Env.ReadFile is unset")
	}
	now := env.Now().UTC()
	inProcess := o.Extract == nil
	if inProcess {
		o.Extract = inProcessExtract(now, o.Home, env.RunDir, o.BdGateway)
	}
	stamp, err := readStamp(env, filepath.Join(dir, stampName))
	if err != nil {
		return res, err
	}
	if !Due(stamp, now, o.DueAfter) {
		return res, nil
	}
	// The command seams are checked only once a run is due: an hour that is not
	// a day's boundary must not fail for a seam it never reaches.
	switch {
	case env.Run == nil:
		return res, errors.New("analysis: Env.Run is unset")
	case env.RunEnv == nil:
		return res, errors.New("analysis: Env.RunEnv is unset, so mango's git and go commands cannot run")
	case inProcess && env.RunDir == nil:
		return res, errors.New("analysis: Env.RunDir is unset, so the in-process extract cannot run its git and bd commands")
	}
	if o.BeforeRun != nil {
		o.BeforeRun(ctx, DuePeriod(stamp, now, o.Every))
	}

	if o.BoxSearch {
		if err := ensureMango(ctx, env, o); err != nil {
			return res, err
		}
	}
	docs := filepath.Join(dir, docsName)
	if err := os.MkdirAll(docs, 0o755); err != nil {
		return res, fmt.Errorf("analysis: %w", err)
	}
	phases := newAnalysisPhases(env, o.Reportf)
	// A day whose extract finished before an earlier run timed out is reused, so
	// this run pays for the analysis steps alone (gt-zd3zsq).
	dayDir, reused := reusableExtract(env, filepath.Join(env.Town, ".runtime", "metrics"), now)
	if reused {
		o.Reportf("analyse: reusing today's extract in %s", dayDir)
	} else {
		dayDir, err = o.Extract(ctx, env.Town, docs)
		if err != nil {
			phases.end("extract")
			return res, fmt.Errorf("extract: %w", err)
		}
	}
	phases.end("extract")
	res.DayDir = dayDir
	columns, rows, explainOnly, err := readExtract(env, dayDir)
	if err != nil {
		phases.end("join")
		return res, err
	}
	explainOnly = withJoinExplainOnly(explainOnly, joinExplainOnlyColumns())
	snaps, err := readSnapshots(env)
	if err != nil {
		phases.end("join")
		return res, err
	}
	peaks, peaksSkipped, err := readPeaks(env, o.Reportf)
	if err != nil {
		phases.end("join")
		return res, err
	}
	helps, err := ReadHelps(env)
	if err != nil {
		phases.end("join")
		return res, err
	}
	respawns, err := ReadRespawns(env)
	if err != nil {
		phases.end("join")
		return res, err
	}
	ciFails, err := ReadCIFailures(env)
	if err != nil {
		phases.end("join")
		return res, err
	}
	reviews, err := ReadReviews(env, o.Reportf)
	if err != nil {
		phases.end("join")
		return res, err
	}

	// The archive is read once, before the join, for the shape columns and the
	// bead-change table.
	changes, changeDropped, changeErr := loadBeadChanges(o)
	joinHeader, joined, cov := Join(columns, rows, snaps, o.MaxAge)
	// Every join after Join keeps each row's bead, so the ids read here are the
	// ones the joins see.
	beads := make([]string, len(joined))
	for i, row := range joined {
		beads[i] = row["bead"]
	}
	// Its own error: a shared err left set here would end the run at the
	// targets check below.
	workUsage, usageErr := ReadWorkUsage(env, beads)
	if usageErr != nil {
		o.Reportf("analyse: work usage not joined, the work_ columns stay empty: %v", usageErr)
		workUsage = map[string]WorkUsage{}
	}
	inputs := joinInputs{peaks: peaks, changes: changes, reviews: reviews, ciFails: ciFails, respawns: respawns, helps: helps, workUsage: workUsage}
	// buildBeadTable applies these joins to its stub rows itself, so it takes the header from before them.
	preJoinHeader := joinHeader
	joinHeader, joined = inputs.apply(joinHeader, joined)
	weekly := panelWeekly(joined, now, o.Reportf)
	cuts := o.EraCuts(env)
	// The options narrow only what the split, and so the search, reads; the
	// joined table and the panel's other figures keep every landing.
	splitRows := underEstimate(joined, o.UnderMinutes)
	eras := SplitByEra(splitRows, cuts)
	if o.WithinLastEra {
		eras = SplitWithinLastEra(splitRows, cuts)
	}
	phases.end("join")
	// With the box search off no mango command runs and the panel's targets is
	// an empty list. The split's dates come from the join, so the panel still
	// names them either way.
	targets := []TargetResult{}
	split := panelSplit(eras.Train, eras.Holdout)
	if o.BoxSearch {
		targets, split, err = analyseTargets(ctx, env, o, joinHeader, eras, explainOnly)
	}
	phases.end("targets")
	if err != nil {
		return res, err
	}
	// The publish phase's line is deferred so every return in its block reports
	// it, failed or not.
	defer phases.end("publish")
	panel := BuildPanel(targets, PanelMeta{
		Items:          len(joined),
		SnapshotHours:  snapshotHours(snaps),
		Weekly:         weekly,
		EstimateBands:  panelBands(joined, now),
		Events:         panelEvents(env, o.Reportf),
		EraMarks:       EraMarks(cuts),
		MissingColumns: panelMissingColumns(joinHeader),
		Split:          split,
		SplitEras:      panelEras(eras),
	}, now)
	panelJSON, err := json.MarshalIndent(panel, "", "  ")
	if err != nil {
		return res, fmt.Errorf("panel: %w", err)
	}
	var joinedCSV bytes.Buffer
	if err := WriteLandings(&joinedCSV, joinHeader, joined); err != nil {
		return res, err
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return res, fmt.Errorf("analysis: %w", err)
	}
	if err := PublishAtomic(dir, panelName, append(panelJSON, '\n')); err != nil {
		return res, err
	}
	if err := PublishAtomic(dir, joinedName, joinedCSV.Bytes()); err != nil {
		return res, err
	}
	// The bead-change table is not a step: a read or write that fails is one
	// line on report, so the panel, the landings and the stamp still publish.
	dropped, err := publishBeadChanges(dir, changes, &changeDropped, changeErr)
	res.BeadChangesDropped = dropped
	if err != nil {
		o.Reportf("analyse: %s not published, the other outputs are: %v", beadChangesName, err)
	} else if len(dropped) > 0 {
		o.Reportf("analyse: %s: %d archive row(s) refused or already counted", beadChangesName, len(dropped))
	}
	if err := publishBeadTable(dir, preJoinHeader, inputs, joined); err != nil {
		o.Reportf("analyse: %s not published, the other outputs are: %v", beadTableName, err)
	}
	if err := publishLandingsScrubbed(dir, joinHeader, joined); err != nil {
		o.Reportf("analyse: %s not published, the other outputs are: %v", landingsScrubbedName, err)
	}
	// A corpus table that fails is one line on report; the stamp still publishes.
	publishCorpus(env, dir, o.Reportf, o.CorpusPublishers())
	// The stamp goes last: everything the run publishes is in place by the time
	// it says the analysis is current.
	if err := PublishAtomic(dir, stampName, []byte(now.Format(time.RFC3339)+"\n")); err != nil {
		return res, err
	}
	res.Ran, res.Landings, res.Panel, res.SnapshotsSkipped = true, len(joined), panel, cov.Skipped
	res.PeaksSkipped = peaksSkipped
	return res, nil
}

// loadBeadChanges reads the history archive once, before the join. An archive
// that is off, unwired or unreadable is an error, and a partial read is dropped
// rather than joined, since a bead whose file could not be read has no shape.
func loadBeadChanges(o AnalysisOptions) ([]BeadChangeRow, Dropped, error) {
	var dropped Dropped
	if o.ArchiveDir == nil {
		return nil, dropped, errors.New("AnalysisOptions.ArchiveDir is unset")
	}
	root, err := o.ArchiveDir()
	if err != nil {
		return nil, dropped, err
	}
	if root == "" {
		return nil, dropped, errors.New("the history archive is off, its archive_dir is unset")
	}
	rows, err := LoadBeadChangesArchive(o.ArchiveFS(root), ".", &dropped)
	if err != nil {
		return nil, dropped, err
	}
	return rows, dropped, nil
}

// publishBeadChanges writes bead-changes.csv into dir from the rows loaded
// before the join. When the table cannot be written, the file a previous run
// left is removed, so a reader finds no table rather than last run's, and the
// error says why. It returns the rows the read and the write refused.
func publishBeadChanges(dir string, rows []BeadChangeRow, dropped *Dropped, loadErr error) ([]DroppedItem, error) {
	err := loadErr
	if err == nil {
		var csv bytes.Buffer
		err = WriteBeadChangesCSV(&csv, rows, dropped)
		if err == nil {
			err = PublishAtomic(dir, beadChangesName, csv.Bytes())
		}
	}
	if err == nil {
		return dropped.Items, nil
	}
	if rmErr := os.Remove(filepath.Join(dir, beadChangesName)); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
		return dropped.Items, fmt.Errorf("%w; the old file could not be removed: %v", err, rmErr)
	}
	return dropped.Items, err
}

// publishBeadTable publishes the per-bead table into dir without the ScrubbedColumn and WideSnapshotColumn names; a failure is reported by the caller, not fatal.
// When the table cannot be written or published, the file a previous run left is removed, so a reader
// finds no table rather than last run's, and the error says why.
func publishBeadTable(dir string, header []string, inputs joinInputs, landed []Row) error {
	beadHeader, beadRows := buildBeadTable(inputs, header, landed, inputs.changes)
	kept, clean := ScrubColumns(beadHeader, beadRows)
	kept, clean = NarrowColumns(kept, clean)
	var table bytes.Buffer
	err := WriteLandings(&table, kept, clean)
	if err == nil {
		err = PublishAtomic(dir, beadTableName, table.Bytes())
	}
	if err == nil {
		return nil
	}
	if rmErr := os.Remove(filepath.Join(dir, beadTableName)); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
		return fmt.Errorf("%w; the old file could not be removed: %v", err, rmErr)
	}
	return err
}

// publishLandingsScrubbed publishes the landings table without the ScrubbedColumn
// and WideSnapshotColumn names, the copy the local mango loads; landings.joined.csv
// stays whole. A failure removes the file a previous run left, as publishBeadTable does.
func publishLandingsScrubbed(dir string, header []string, rows []Row) error {
	kept, clean := ScrubColumns(header, rows)
	kept, clean = NarrowColumns(kept, clean)
	var table bytes.Buffer
	err := WriteLandings(&table, kept, clean)
	if err == nil {
		err = PublishAtomic(dir, landingsScrubbedName, table.Bytes())
	}
	if err == nil {
		return nil
	}
	if rmErr := os.Remove(filepath.Join(dir, landingsScrubbedName)); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
		return fmt.Errorf("%w; the old file could not be removed: %v", err, rmErr)
	}
	return err
}

// readStamp reads when the last analysis published. A missing or unparseable
// stamp is the zero time, which is due.
func readStamp(env Env, path string) (time.Time, error) {
	data, err := env.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("analysis stamp %s: %w", path, err)
	}
	at, err := time.Parse(time.RFC3339, strings.TrimSpace(string(data)))
	if err != nil {
		return time.Time{}, nil
	}
	return at, nil
}

// inProcessExtract is the daily extract run in this process, the three calls
// the extract command makes: the town's sources read through RealEnv into the
// docs directory it is given, the extract written under the town's runtime for
// the local day, and the caches saved so the next run reads each bead and
// commit once. It returns the day directory the extract wrote. run is the
// runner every git and bd command goes through; home is the directory the
// extract's town and docs defaults join to, empty for the process's own;
// bdGateway is the check RealEnv runs before it reads the town; RealEnv refuses
// nil, so RunAnalysis refuses an unset field before it calls this.
func inProcessExtract(now time.Time, home string, run RunnerDir, bdGateway BdGatewayCheck) func(ctx context.Context, town, docsDir string) (string, error) {
	return func(ctx context.Context, town, docsDir string) (string, error) {
		real, err := RealEnv(ctx, RealEnvOptions{
			Today:     now.Local().Format("2006-01-02"),
			Town:      town,
			DocsDir:   docsDir,
			Home:      home,
			Run:       run,
			BdGateway: bdGateway,
		})
		if err != nil {
			return "", err
		}
		if _, err := Extract(ctx, real.Extract); err != nil {
			return "", err
		}
		if err := SaveCaches(real.Extract, real.Town); err != nil {
			return "", err
		}
		return real.Extract.OutDir, nil
	}
}

// reusableExtract returns the local day's extract directory under metricsDir,
// the parent inProcessExtract writes into, when LoadResult reads a complete
// extract there. The footer is the last file an extract writes, so a footer that
// reads means the day's extract finished. A missing or unreadable footer, or a
// weekly.csv that does not read, is ok false: the caller runs the extract again
// rather than reuse a partial one. It reads the directory and never writes.
func reusableExtract(env Env, metricsDir string, now time.Time) (dayDir string, ok bool) {
	dayDir = filepath.Join(metricsDir, now.Local().Format(time.DateOnly))
	if _, err := LoadResult(env, dayDir); err != nil {
		return "", false
	}
	return dayDir, true
}

// runEnv runs argv through the RunEnv seam. A seam that is unset is an error
// rather than a command that never ran.
func runEnv(ctx context.Context, env Env, argv []string) ([]byte, error) {
	if env.RunEnv == nil {
		return nil, fmt.Errorf("analysis: Env.RunEnv is unset, so %s cannot run", argv[0])
	}
	return env.RunEnv(ctx, argv, nil)
}

// readExtract reads the landings and the explain-only columns the extract wrote
// into dir, with the CSV header Join keeps as the joined table's own. A missing
// sidecar names no explain-only column: it is additive to the CSV, so its
// absence is not an analysis without landings.
func readExtract(env Env, dir string) (columns []string, rows []Row, explainOnly []string, err error) {
	data, err := env.ReadFile(filepath.Join(dir, landingsName))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", landingsName, err)
	}
	columns, rows, err = ReadLandings(bytes.NewReader(data))
	if err != nil {
		return nil, nil, nil, err
	}
	side, err := env.ReadFile(filepath.Join(dir, sidecarName))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return columns, rows, nil, nil
	case err != nil:
		return nil, nil, nil, fmt.Errorf("%s: %w", sidecarName, err)
	}
	explainOnly, err = ReadSidecar(bytes.NewReader(side))
	if err != nil {
		return nil, nil, nil, err
	}
	return columns, rows, explainOnly, nil
}

// readSnapshots reads the town's snapshot log. No log at all is no snapshots:
// the landings still publish, with every snap_ cell empty.
func readSnapshots(env Env) ([]Record, error) {
	data, err := env.ReadFile(SnapshotPath(env.Town))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("snapshots: %w", err)
	}
	return ReadSnapshots(bytes.NewReader(data))
}

// snapshotHours is the hours of history the snapshots span, so the panel says
// how much the joined cells actually cover. A single snapshot is no span.
func snapshotHours(snaps []Record) int {
	var first, last time.Time
	for _, rec := range snaps {
		at, err := time.Parse(time.RFC3339, rec.TS)
		if err != nil {
			continue
		}
		if first.IsZero() || at.Before(first) {
			first = at
		}
		if last.IsZero() || at.After(last) {
			last = at
		}
	}
	if first.IsZero() {
		return 0
	}
	return int(last.Sub(first).Round(time.Hour) / time.Hour)
}

// panelWeekly is the panel's trend: the town's own weeks, the thin ones and the
// ones no rejected share could be read from left out. Each week whose seven
// days run past now is marked partial. A builder error goes on the analysis's
// report line and leaves the series empty, the same policy as panelEvents'
// file, so a trend the panel cannot draw costs the trend rather than the day's
// panel. A week label the panel cannot date is left out and named on the same
// line, since it can neither be placed nor called complete. The builder sorts
// its rows oldest first, so BuildPanel keeps the newest of them.
func panelWeekly(landings []Row, now time.Time, reportf func(format string, args ...any)) []PanelWeek {
	rows, err := BuildWeekly(landings, nil, nil, nil, nil, nil)
	if err != nil {
		reportf("metrics: %v; the panel carries no weekly trend", err)
		return nil
	}
	series := make([]PanelWeek, 0, len(rows))
	for _, row := range rows {
		if row.Rig != "ALL" || row.Thin || row.RejectedShare == nil {
			continue
		}
		start, err := time.Parse(time.DateOnly, row.Week)
		if err != nil {
			reportf("metrics: week %q names no calendar day: %v; the panel leaves it out", row.Week, err)
			continue
		}
		series = append(series, PanelWeek{
			Week:          row.Week,
			Landings:      row.Landings,
			RejectedShare: *row.RejectedShare,
			// The week is partial until its seventh day ends: a week ending
			// exactly at now is complete.
			Partial: start.AddDate(0, 0, 7).After(now),
		})
	}
	return series
}

// panelBands is the panel's estimate bands, counted over the joined landings so
// the bands and the landings the panel publishes are the same rows. The builder
// reports no error: a row it cannot read counts for no band, so the bands are
// never the reason the day's panel fails to publish.
func panelBands(joined []Row, now time.Time) []PanelBand {
	return BuildEstimateBands(joined, now)
}

// panelEvents is the regime events the panel marks, as the reader returns them;
// BuildPanel establishes the order, validity and cap it writes. A file the
// reader cannot use costs the panel that file's marks rather than the run, so
// the error goes on the analysis's own report line and the panel carries the
// marks the reader could still read (the settings events, when only the runtime
// record is bad).
func panelEvents(env Env, reportf func(format string, args ...any)) []PanelEvent {
	events, err := ReadRegimeEvents(env)
	if err != nil {
		reportf("metrics: %v; the panel carries the events that could be read (%d)", err, len(events))
	}
	marked := make([]PanelEvent, 0, len(events))
	for _, event := range events {
		marked = append(marked, PanelEvent{Date: event.Date, What: event.What})
	}
	return marked
}

// ensureMango rebuilds the mango binary when origin/main moved since the build
// that made it, and records the new head in <MangoBin>.sha only after the build
// succeeds, so a failed build leaves the old head to be retried. With no go on
// PATH nothing is built: the binary at <MangoBin> is used as it is.
func ensureMango(ctx context.Context, env Env, o AnalysisOptions) error {
	if _, err := o.LookPath("go"); err != nil {
		return noBuildMango(o.MangoBin)
	}
	out, err := runEnv(ctx, env, []string{"git", "--git-dir", o.MangoGitDir, "rev-parse", "origin/main"})
	if err != nil {
		return fmt.Errorf("mango head: %w", err)
	}
	head := strings.TrimSpace(string(out))
	if head == "" {
		return fmt.Errorf("mango head: %s named no commit", o.MangoGitDir)
	}
	shaPath := filepath.Join(filepath.Dir(o.MangoBin), mangoShaName)
	built := ""
	if data, err := env.ReadFile(shaPath); err == nil {
		built = strings.TrimSpace(string(data))
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s: %w", shaPath, err)
	}
	if !NeedRebuild(built, head) {
		if _, err := os.Stat(o.MangoBin); err == nil {
			return nil
		}
		// A sha with no binary behind it is not a build: rebuild from the head
		// the sha records rather than leaving every mango call to fail.
	}
	archive, err := runEnv(ctx, env, []string{"git", "--git-dir", o.MangoGitDir, "archive", "--format=tar", "origin/main"})
	if err != nil {
		return fmt.Errorf("mango archive: %w", err)
	}
	src, err := os.MkdirTemp("", "gt-mango-build-*")
	if err != nil {
		return fmt.Errorf("mango build: %w", err)
	}
	defer func() { _ = os.RemoveAll(src) }()
	if err := extractTar(src, archive); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(o.MangoBin), 0o755); err != nil {
		return fmt.Errorf("mango build: %w", err)
	}
	moduleDir := filepath.Join(src, o.BuildModuleDir)
	if _, err := runEnv(ctx, env, []string{"go", "build", "-C", moduleDir, "-o", o.MangoBin, o.BuildTarget}); err != nil {
		return fmt.Errorf("mango build: %w", err)
	}
	return PublishAtomic(filepath.Dir(o.MangoBin), mangoShaName, []byte(head+"\n"))
}

// noBuildMango is ensureMango's answer when go is not on PATH: the binary at
// bin is used as it is, and a missing one is an error that names its path and
// says the daemon image carries the binary. A stat that fails for any other
// reason is returned as it is, not read as a missing binary.
func noBuildMango(bin string) error {
	_, err := os.Stat(bin)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("mango: no go on PATH to build it, and no binary at %s: the daemon image carries the binary there", bin)
	default:
		return fmt.Errorf("mango: %w", err)
	}
}

// extractTar writes an archive's regular files below dir. Link entries are
// dropped: a source tree builds from its files, and a link is the one entry
// that could write outside dir.
func extractTar(dir string, data []byte) error {
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("mango archive: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		path, err := archivePath(dir, hdr.Name)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("mango archive: %w", err)
		}
		if err := writeFile(path, tr); err != nil {
			return fmt.Errorf("mango archive: %w", err)
		}
	}
}

// archivePath is the path an archive entry lands at, refused when the entry
// would land outside dir.
func archivePath(dir, name string) (string, error) {
	path := filepath.Join(dir, filepath.FromSlash(name))
	if path != dir && !strings.HasPrefix(path, dir+string(filepath.Separator)) {
		return "", fmt.Errorf("mango archive: %q lands outside the source directory", name)
	}
	return path, nil
}

// writeFile writes r to path, readable because go build reads it.
func writeFile(path string, r io.Reader) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// analyseTargets runs the mango stage for every target whose training split
// holds MangoMinSupport positives, and reports every target's split counts
// either way. It also reports the day range the split covered. The caller cut the
// eras once for the whole analysis, so the panel and every target read the same
// split, and the day range is taken from that split rather than from whichever
// target happens to come first.
func analyseTargets(ctx context.Context, env Env, o AnalysisOptions, header []string, eras EraSplit, explainOnly []string) ([]TargetResult, PanelSplit, error) {
	results := make([]TargetResult, 0, len(mangoTargets))
	split := panelSplit(eras.Train, eras.Holdout)
	for _, target := range mangoTargets {
		p := Prepare(header, eras, explainOnly, target)
		if p.TrainPositives < MangoMinSupport {
			results = append(results, skipTarget(target, p))
			continue
		}
		res, err := analyseTarget(ctx, env, o, p, target)
		if err != nil {
			return nil, PanelSplit{}, err
		}
		results = append(results, res)
	}
	return results, split, nil
}

// skipTarget is a target's counts with no box: too few training positives is
// not evidence either way, so its panel line carries the counts and not-yet.
func skipTarget(target string, p Prepared) TargetResult {
	return TargetResult{
		Target:           target,
		TrainN:           len(p.Train),
		TrainPositives:   p.TrainPositives,
		HoldoutN:         len(p.Holdout),
		HoldoutPositives: p.HoldoutPositives,
		LastPositiveAt:   p.LastPositiveAt,
	}
}

// analyseTarget writes the target's split, runs the mango stage over it, and
// measures the boxes on the holdout.
func analyseTarget(ctx context.Context, env Env, o AnalysisOptions, p Prepared, target string) (TargetResult, error) {
	dir, err := os.MkdirTemp("", "gt-mango-*")
	if err != nil {
		return TargetResult{}, fmt.Errorf("mango %s: %w", target, err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	open := func(path string) (io.WriteCloser, error) { return os.Create(path) }
	if err := WriteSplit(p, dir, open); err != nil {
		return TargetResult{}, fmt.Errorf("mango %s split: %w", target, err)
	}
	out, err := RunMango(ctx, env.Run, o.MangoBin, dir, target, MangoOptions{ReadFile: env.ReadFile})
	if err != nil {
		return TargetResult{}, fmt.Errorf("mango %s: %w", target, err)
	}
	return measureTarget(target, p, out.Boxes, MangoMinSupport), nil
}
