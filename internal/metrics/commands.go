package metrics

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/storypoints"
	"github.com/steveyegge/gastown/internal/storypoints/estlog"
)

// The command layer: Main, the four steps it runs (extract, mango, backtest,
// report) and all, which runs them in that order. One invocation wires the town
// once and every step reads that wiring, so a run of all costs one town read.

// The subcommands Main accepts, named as the usage line names them.
const (
	CommandExtract  = "extract"
	CommandMango    = "mango"
	CommandBacktest = "backtest"
	CommandReport   = "report"
	CommandAll      = "all"
	// CommandStoryPoints is the story-points shadow report. It is not part of
	// CommandAll: it reads the extract's table and prints, it writes no digest.
	CommandStoryPoints = "storypoints"
	// CommandStoryPointsTrain is the monthly retrain of the story-points weights. It
	// writes a proposed file and a report, never the checked-in weights, and is not
	// part of CommandAll.
	CommandStoryPointsTrain = "storypoints-train"
	// CommandStoryPointsAdopt decides the day's proposed story-points weights and,
	// when they are adopted, writes them as the town's runtime weights, keeping the
	// weights they replaced as numbered versions. With StoryPointsRevert it
	// restores the newest version instead of adopting a proposal.
	CommandStoryPointsAdopt = "storypoints-adopt"
	// CommandStoryPointsEval prints the held-out error of the story-points
	// estimate over the town's landed beads. It writes nothing and is not part of
	// CommandAll.
	CommandStoryPointsEval = "storypoints-eval"
)

// usageText is Main's answer to an argv that names no command, kept verbatim so
// an operator's answer does not change with this layer.
const usageText = "usage: town-metrics extract|mango|backtest|report|all   (run under `nice`, on demand only)"

// mangoBinEnv names the mango binary lookup takes as given.
const mangoBinEnv = "MANGO_BIN"

// mangoSummaryName is the per-target counts the mango section leaves beside
// its text for the backtest to read.
const mangoSummaryName = "mango-summary.json"

// Commands is one invocation of the command layer: the day it reports, the
// wiring that reads the town, and the seams the steps after the extract read
// through.
type Commands struct {
	// Today is the day the run reports, as YYYY-MM-DD; it names the extract's
	// output directory and the digest.
	Today string
	// Town is the town root; empty is TOWN_METRICS_TOWN, else the workspace the
	// process runs in, else the home directory's gt.
	Town string
	// Wire builds the day's town; nil wires the host's real env.
	Wire func(ctx context.Context) (RealTown, error)
	// BdGateway is the gateway check the default Wire runs before it reads the
	// town. The decision is required: the host injects a check (gt-g8oimf), and
	// a caller that means "no check" passes BdGatewayNone, because the extract
	// refuses a nil field (gt-xzo9xr).
	BdGateway BdGatewayCheck
	// Env reads the files the mango section, backtest and report read; nil is
	// OSEnv over the town Wire returned.
	Env Env
	// Mango finds the mango binary for a town; nil is FindMango over the
	// host's environment and PATH.
	Mango func(town string) string
	// Out takes the receipt lines; nil is the process's stdout.
	Out io.Writer
	// Progress takes the weekly run's embedding-progress line; nil is stderr.
	Progress io.Writer
	// StoryPointsBase is the checked-in story-points weights the retrain keeps from
	// and compares against; nil is storypoints.Default().
	StoryPointsBase *storypoints.Weights
	// Embedder embeds a bead's section text for the retrain; nil is the ollama
	// embedder the checked-in weights name, at STORYPOINTS_EMBED_URL.
	Embedder storypoints.Embedder
	// StoryPointsRevert asks storypoints-adopt to restore the newest runtime
	// weights version instead of adopting the day's proposal.
	StoryPointsRevert bool
	// StoryPointsAutoAdopt is story_points.auto_adopt: the weekly run adopts its
	// proposal only when the rank rule and the error rule both pass. Off, the
	// weekly run adopts by the rank rule alone, as it did before the key existed.
	// The manual storypoints-adopt does not read it.
	StoryPointsAutoAdopt bool
	// AutoAdoptReader answers story_points.auto_adopt lazily: the weekly run calls it once,
	// after its week guard says the retrain is due, and its answer replaces
	// StoryPointsAutoAdopt. A week that is not due never calls it; an error stops the run
	// before the retrain. Nil keeps StoryPointsAutoAdopt (off by default).
	AutoAdoptReader func() (bool, error)
	// StoryPointsSince is storypoints-eval's --since DATE: a YYYY-MM-DD day, and
	// the test part is the rows landed at or after it. Empty scores the newest
	// three rows in ten.
	StoryPointsSince string
	// StoryPointsJSON asks storypoints-eval for its --json form: the counts and
	// the base, capped and split tables as one JSON object instead of text, with
	// the figures the text tables print.
	StoryPointsJSON bool
	// Now is the clock the weekly retrain reads its last run and stamps its own;
	// nil is the wall clock.
	Now func() time.Time
	// Budget bounds the due weekly run; zero is StoryPointsWeeklyBudget.
	Budget time.Duration
	// BudgetContext makes the due run's budget context from the caller's and the
	// budget; nil is context.WithTimeout. A test supplies one to end the budget
	// at the step it means, so no wall clock spends it at an earlier step.
	BudgetContext func(parent context.Context, budget time.Duration) (context.Context, context.CancelFunc)
	// storyPointsStore is the filesystem storypoints-adopt lists, writes and
	// deletes beside the runtime weights. The zero value is the host's; a test
	// fills the one function it needs to refuse.
	storyPointsStore storyPointsStore
}

// withDefaults fills each seam the caller left unset with the host's, so the
// zero Commands runs the real town.
func (c Commands) withDefaults() Commands {
	if c.Wire == nil {
		c.Wire = func(ctx context.Context) (RealTown, error) {
			return RealEnv(ctx, RealEnvOptions{Today: c.Today, Town: c.Town, Run: OSRunnerDir(DefaultAllowEnv), BdGateway: c.BdGateway})
		}
	}
	if c.Mango == nil {
		c.Mango = func(town string) string { return FindMango(town, MangoLookup{}) }
	}
	if c.Out == nil {
		c.Out = os.Stdout
	}
	if c.Progress == nil {
		c.Progress = os.Stderr
	}
	return c
}

// Main is the whole command layer: it runs argv's one subcommand and returns 2
// for an argv that names no command, 1 for a step that failed, 0 otherwise,
// with the failure returned as an error naming the step. The usage line goes to
// Out, so a test reads the same answer an operator sees.
func Main(ctx context.Context, argv []string, c Commands) (int, error) {
	c = c.withDefaults()
	if len(argv) != 1 || !isCommand(argv[0]) {
		return 2, c.receipt("%s", usageText)
	}
	if err := Run(ctx, argv[0], c); err != nil {
		return 1, err
	}
	return 0, nil
}

// Run executes one named subcommand. It is the whole command layer Main
// dispatches to, and the seam a cobra subcommand calls with its own name.
func Run(ctx context.Context, command string, c Commands) error {
	c = c.withDefaults()
	if !isCommand(command) {
		return fmt.Errorf("metrics: %q is not a subcommand", command)
	}
	real, env, err := c.wire(ctx)
	if err != nil {
		return fmt.Errorf("%s: %w", command, err)
	}
	if command == CommandExtract || command == CommandAll {
		if err := c.runExtract(ctx, real); err != nil {
			return fmt.Errorf("extract: %w", err)
		}
	}
	if command == CommandMango || command == CommandAll {
		if err := c.runMango(ctx, real, env); err != nil {
			return fmt.Errorf("mango: %w", err)
		}
	}
	if command == CommandBacktest || command == CommandAll {
		if err := c.runBacktest(real, env); err != nil {
			return fmt.Errorf("backtest: %w", err)
		}
	}
	if command == CommandReport || command == CommandAll {
		if err := c.runReport(real, env); err != nil {
			return fmt.Errorf("report: %w", err)
		}
	}
	if command == CommandStoryPoints {
		if err := c.runStoryPoints(real, env); err != nil {
			return fmt.Errorf("storypoints: %w", err)
		}
	}
	if command == CommandStoryPointsTrain {
		if _, err := c.runStoryPointsTrain(ctx, real, env); err != nil {
			return fmt.Errorf("storypoints-train: %w", err)
		}
	}
	if command == CommandStoryPointsAdopt {
		if err := c.runStoryPointsAdopt(ctx, real, env); err != nil {
			return fmt.Errorf("storypoints-adopt: %w", err)
		}
	}
	if command == CommandStoryPointsEval {
		if err := c.runStoryPointsEval(real); err != nil {
			return fmt.Errorf("storypoints-eval: %w", err)
		}
	}
	return nil
}

// isCommand reports whether name is one of main's subcommands.
func isCommand(name string) bool {
	switch name {
	case CommandExtract, CommandMango, CommandBacktest, CommandReport, CommandAll, CommandStoryPoints, CommandStoryPointsTrain, CommandStoryPointsAdopt, CommandStoryPointsEval:
		return true
	}
	return false
}

// wire builds the day's town and the env the later steps read: the Env the
// caller named, else the host's over the town just wired. The env's Town is the
// wired one, so a caller that supplies only file seams still reads the town the
// extract read.
func (c Commands) wire(ctx context.Context) (RealTown, Env, error) {
	real, err := c.Wire(ctx)
	if err != nil {
		return RealTown{}, Env{}, err
	}
	env := c.Env
	if env.ReadFile == nil {
		env = OSEnv(real.Town)
	}
	env.Town = real.Town
	return real, env, nil
}

// runExtract is main's extract step: the extract over the wired town with its
// caches saved, and the receipt naming what it wrote.
func (c Commands) runExtract(ctx context.Context, real RealTown) error {
	result, err := Extract(ctx, real.Extract)
	if err != nil {
		return err
	}
	if err := SaveCaches(real.Extract, real.Town); err != nil {
		return err
	}
	return c.receipt("extract: %d landings, %d weekly rows -> %s",
		len(result.Landings), len(result.Weekly), real.Extract.OutDir)
}

// runMango is main's mango step: the findings section written into the
// extract's output directory, with the receipt naming whether mango ran. A
// host without mango says so in the section's first line, which is the receipt.
func (c Commands) runMango(ctx context.Context, real RealTown, env Env) error {
	text, err := WriteMangoSection(ctx, env, real.Extract.OutDir, c.Mango(real.Town), MangoSectionOptions{})
	if err != nil {
		return err
	}
	line := "section written"
	if strings.HasPrefix(text, "mango binary") {
		line = firstLine(text)
	}
	return c.receipt("mango: %s", line)
}

// runBacktest is main's backtest step: the section written into the extract's
// output directory, which the report reads back.
func (c Commands) runBacktest(real RealTown, env Env) error {
	if _, err := WriteBacktest(env, real.Extract.OutDir, real.DocsDir); err != nil {
		return err
	}
	return c.receipt("backtest: section written")
}

// runStoryPoints is main's storypoints step: the shadow report over the
// landings table today's extract wrote, else over the newest extract that wrote
// one, printed to Out. When the table came from another day, the report's first
// line names that day, so a run before the daily extract still says which
// extract it read.
func (c Commands) runStoryPoints(real RealTown, env Env) error {
	dir, data, err := storyPointsExtract(env, real.Extract.OutDir)
	if err != nil {
		return err
	}
	if dir != real.Extract.OutDir {
		if err := c.receipt("story points: today's extract is missing; reading the %s extract", filepath.Base(dir)); err != nil {
			return err
		}
	}
	_, rows, err := ReadLandings(bytes.NewReader(data))
	if err != nil {
		return err
	}
	return WriteStoryPointsReport(c.Out, rows)
}

// storyPointsExtract resolves the extract storypoints reads: outDir when it
// holds a landings table, else the newest directory named for a day that does.
// The extract writes the day's directory directly under the metrics root
// (RealEnv joins the runtime's metrics directory to the day), so the root is
// outDir's parent.
//
// A table or directory that cannot be read is an error, never a reason to fall
// back: only an absent table sends the search to an older day.
func storyPointsExtract(env Env, outDir string) (dir string, data []byte, err error) {
	today := filepath.Join(outDir, landingsName)
	data, err = env.ReadFile(today)
	switch {
	case err == nil:
		return outDir, data, nil
	case !errors.Is(err, fs.ErrNotExist):
		return "", nil, fmt.Errorf("read %s: %w", today, err)
	}
	if env.ReadDir == nil {
		return "", nil, errors.New("story points: Env.ReadDir is unset")
	}
	root := filepath.Dir(outDir)
	entries, err := env.ReadDir(root)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", nil, noExtractError(root)
	case err != nil:
		return "", nil, fmt.Errorf("list %s: %w", root, err)
	}
	for _, day := range extractDays(entries) {
		path := filepath.Join(root, day, landingsName)
		data, err := env.ReadFile(path)
		switch {
		case err == nil:
			return filepath.Dir(path), data, nil
		case errors.Is(err, fs.ErrNotExist):
			continue
		default:
			return "", nil, fmt.Errorf("read %s: %w", path, err)
		}
	}
	return "", nil, noExtractError(root)
}

// extractDays is the day directories among entries, newest first. Only a
// canonical YYYY-MM-DD directory is an extract's day; the metrics root's cache
// and latest directories are not candidates. Canonical day names sort as their
// dates do.
func extractDays(entries []DirEntry) []string {
	days := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir {
			continue
		}
		if _, err := time.Parse(time.DateOnly, entry.Name); err != nil {
			continue
		}
		days = append(days, entry.Name)
	}
	slices.SortFunc(days, func(a, b string) int { return cmp.Compare(b, a) })
	return days
}

// noExtractError is storypoints' answer to no extract holding a landings table:
// it names the root searched and the step that writes one.
func noExtractError(root string) error {
	return errNoExtract{msg: fmt.Sprintf("no %s under %s (run %s first)", landingsName, root, CommandExtract)}
}

// errNoExtract is the no-extract failure's type: the weekly run tells it from any
// other failure, because the extract writes the day's landings table later in the
// day and the next hour can find it.
type errNoExtract struct {
	msg string
	err error
}

func (e errNoExtract) Error() string { return e.msg }
func (e errNoExtract) Unwrap() error { return e.err }

// weeklyEmbedderError is a failure the embedder returned. The weekly run tells it
// from any other failure because an embedder that was unreachable may answer the
// next hour.
type weeklyEmbedderError struct{ err error }

func (e weeklyEmbedderError) Error() string { return e.err.Error() }
func (e weeklyEmbedderError) Unwrap() error { return e.err }

// weeklyStoreTimeoutError is a bead-store read that ran out of time. The weekly
// run tells it from any other bead-store failure because a read that timed out
// may answer the next hour.
type weeklyStoreTimeoutError struct{ err error }

func (e weeklyStoreTimeoutError) Error() string { return e.err.Error() }
func (e weeklyStoreTimeoutError) Unwrap() error { return e.err }

// weeklyEmbedder marks every failure its inner embedder returns as the embedder's.
type weeklyEmbedder struct{ inner storypoints.Embedder }

func (e weeklyEmbedder) Embed(ctx context.Context, text string) ([]float32, error) {
	v, err := e.inner.Embed(ctx, text)
	if err != nil {
		return nil, weeklyEmbedderError{err: err}
	}
	return v, nil
}

// weeklyRetryable says whether the next hour can meet err differently: the day's
// landings table the extract has not written yet, an embedder that did not
// answer, or a bead-store read that timed out. Any other failure fails the same
// way on the same files, so it spends the week instead of wiring the town every
// hour of it.
func weeklyRetryable(err error) bool {
	var noExtract errNoExtract
	var embedder weeklyEmbedderError
	var storeTimeout weeklyStoreTimeoutError
	return errors.As(err, &noExtract) || errors.As(err, &embedder) || errors.As(err, &storeTimeout)
}

// extractRanYesterday says whether the extract ran on the day before the run's
// day: the landings table of the day directory before the wired one sits under
// the same metrics root. The run's day is the directory the Wire built for today,
// which the extract names from the clock it runs on, so the check reads no clock
// of its own and cannot name a different day than the one the steps read. A table
// that is not there is false; a day directory that is not named for a date, and a
// table that cannot be read, are errors: neither is counted as a day the extract
// did not run. The reader is the env's, which wire fills, as the steps' own reads
// use it.
func extractRanYesterday(env Env, outDir string) (bool, error) {
	day, err := time.Parse(time.DateOnly, filepath.Base(outDir))
	if err != nil {
		return false, fmt.Errorf("story points weekly: %s is not named for a day, so the previous day's extract cannot be found", outDir)
	}
	path := filepath.Join(filepath.Dir(outDir), day.AddDate(0, 0, -1).Format(time.DateOnly), landingsName)
	_, err = env.ReadFile(path)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	default:
		return false, fmt.Errorf("read the previous day's extract %s: %w", path, err)
	}
}

// StoryPointsWeeklyEvery is how often the hour retrains the story-point weights
// and adopts them: a week. The stamp the week is counted from is the last run
// that reached a decision, not the last run that tried.
const StoryPointsWeeklyEvery = 7 * 24 * time.Hour

// StoryPointsWeeklyBudget is the due run's own deadline: ten minutes, inside
// the plugin's fifteen-minute timeout.
const StoryPointsWeeklyBudget = 10 * time.Minute

// storyPointsWeeklyWait is the line when the budget ends, naming the step that ended.
const storyPointsWeeklyWait = "story points weekly: waiting: the %s budget ended while %s; the next hour continues from the embedding cache"

// weeklyBudgetEnded says whether the run's own budget, not the caller's context
// and not an error carrying context.DeadlineExceeded, ended the step.
func weeklyBudgetEnded(parent, budgetCtx context.Context) bool {
	return parent.Err() == nil && budgetCtx.Err() == context.DeadlineExceeded
}

// storyPointsWeeklyStampName is the file beside the runtime weights that holds
// the time the weekly retrain and adoption last reached a decision.
const storyPointsWeeklyStampName = "weekly.stamp"

// storyPointsWeeklyFailedName is the file beside the stamp that holds the
// failure of a run that spent the week: the time and the error's first line.
const storyPointsWeeklyFailedName = "weekly.failed"

// RunStoryPointsWeekly is the hour's weekly story-points job: when a week has
// passed since the last retrain reached a decision it runs the retrain and then,
// the adoption: by the stronger rule with StoryPointsAutoAdopt on, by the rank rule alone with it off.
// It writes one line to Out naming the outcome. A run inside the week writes the
// line saying so and reads nothing else.
//
// The week is kept in Commands.Town, which must be named: the guard is read
// before the town is wired, because wiring runs git over every rig and an hour
// that is not due must not pay for it. The steps that run once the week is due
// take the town the Wire returns.
//
// A decision — the proposal adopted, the rule's rejection with its reason, or a
// retrain that has too few rows to fit — is stored as the week's last run, so
// the week is spent however it was decided, and clears the weekly.failed an
// earlier spent week left beside the stamp. A step that failed is written on the
// line and returned as the run's error so the hour exits non-zero, except for the
// three failures that leave the week unspent for the next hour: an extract that has
// not run for the day yet is an expected wait — its line is written and the run
// succeeds — but only while the previous day's extract is under the metrics root,
// so an extract that has not run for a whole day is still returned as the error;
// an unreachable embedder is returned as the error; a bead-store read that timed
// out is returned as the error. Any other failure
// spends the week, with its error on the line: the same files and the same code
// fail the same way, and a retry every hour of the week wires the town each time
// for nothing. A due run ends itself at Commands.Budget (zero is StoryPointsWeeklyBudget), and its
// line names the step: an end while wiring the town, retraining or checking the last adoption is a
// wait that records no stamp and returns nil, so the week stays open. That end is read from the
// budget context's expiry: an inner error carrying context.DeadlineExceeded is the step's failure,
// and when that failure is a bead-store read it leaves the week unspent for the next hour.
// The adoption decision that follows the retrain embeds only texts the retrain
// cached and writes files without a context, so the budget cannot end inside the
// write: a failure there is the decision's own.
//
// What the run cannot read fails it: a last-run stamp that cannot be read or
// does not hold a time, a town that was not named or wired, and a decision that
// cannot be recorded. The first two are a guard whose input is unknown, and a
// guard that cannot say whether the week is spent does not retrain; a decision
// that could not be recorded would be taken again by the next hour.
func (c Commands) RunStoryPointsWeekly(ctx context.Context) error {
	c = c.withDefaults()
	if c.Town == "" {
		return errors.New("story points weekly: Commands.Town is unset, so there is no last-run stamp to read")
	}
	stampPath := storyPointsWeeklyStampPath(c.Town)
	guard := c.Env
	if guard.ReadFile == nil {
		guard = OSEnv(c.Town)
	}
	last, err := storyPointsWeeklyLastRun(guard, stampPath)
	if err != nil {
		return err
	}
	now := c.now().UTC()
	if !Due(last, now, StoryPointsWeeklyEvery) {
		return c.receipt("story points weekly: not due, the last run is under %s old", StoryPointsWeeklyEvery)
	}
	budget := cmp.Or(c.Budget, StoryPointsWeeklyBudget)
	parent := ctx
	budgetContext := context.WithTimeout
	if c.BudgetContext != nil {
		budgetContext = c.BudgetContext
	}
	ctx, cancel := budgetContext(parent, budget)
	defer cancel()
	if c.AutoAdoptReader != nil {
		on, err := c.AutoAdoptReader()
		if err != nil {
			return fmt.Errorf("story points weekly: reading story_points.auto_adopt: %w", err)
		}
		c.StoryPointsAutoAdopt = on
	}
	real, env, err := c.wire(ctx)
	if err != nil {
		if weeklyBudgetEnded(parent, ctx) {
			return c.receipt(storyPointsWeeklyWait, budget, "wiring the town")
		}
		return fmt.Errorf("story points weekly: %w", err)
	}
	if real.Town == "" {
		return errors.New("story points weekly: the wired town is empty, so there is nowhere to record the last run")
	}
	// The stamp is recorded beside the runtime weights, so it follows the town the
	// steps write, which is the one the Wire returned.
	stampPath = storyPointsWeeklyStampPath(real.Town)
	// The embedder both steps read is the caller's, else the default the base
	// weights name, marked so a failure it returns is known to be the embedder's.
	base := storypoints.Default()
	if c.StoryPointsBase != nil {
		base = *c.StoryPointsBase
	}
	embedder := c.Embedder
	if embedder == nil {
		embedder = storyPointsEmbedder(base, os.Getenv)
	}
	// The run's embeddings are cached under the town, so one killed at the hour's
	// cap keeps what it embedded and the next hour embeds only the rest
	// (gt-tibj01). A cache that cannot be read is not an empty one, so its
	// failure goes through weeklyFailure like a step that could not run.
	cachePath := filepath.Join(real.Town, ".runtime", "metrics", "embed-cache.jsonl")
	cached, err := storypoints.NewCachedEmbedder(embedder, cachePath, base.EmbeddingModel())
	if err != nil {
		return c.weeklyFailure(env, real.Extract.OutDir, stampPath, now, err)
	}
	embedder = weeklyEmbedder{inner: cached}
	// The week-after check judges the last adoption before this week's proposal can
	// replace the weights it kept.
	if err := c.checkStoryPointsAdoption(ctx, real, env, embedder, now); err != nil {
		if weeklyBudgetEnded(parent, ctx) {
			return c.receipt(storyPointsWeeklyWait, budget, "checking the last adoption")
		}
		return c.weeklyFailure(env, real.Extract.OutDir, stampPath, now, err)
	}
	// The retrain's report goes to the day's directory; Out carries the hour's one
	// line and not the report beside it.
	train := c
	train.Out = io.Discard
	train.Embedder = embedder
	// The progress line goes out after the train returns and before the
	// adoption, so a run the hour kills after it still says how far it got.
	trained, trainErr := train.runStoryPointsTrain(ctx, real, env)
	progressErr := c.writeStoryPointsWeeklyProgress(cachePath, cached)
	if trainErr != nil && weeklyBudgetEnded(parent, ctx) {
		return errors.Join(c.receipt(storyPointsWeeklyWait, budget, "retraining"), progressErr)
	}
	if err := errors.Join(trainErr, progressErr); err != nil {
		if !errors.Is(err, storypoints.ErrTooFewSamples) {
			return c.weeklyFailure(env, real.Extract.OutDir, stampPath, now, err)
		}
		if err := c.recordStoryPointsWeeklyRun(stampPath, now); err != nil {
			return err
		}
		return errors.Join(c.compactStoryPointsLog(real.Town, trained, now), c.clearStoryPointsWeeklyFailed(stampPath),
			c.receipt("story points weekly: skipped: %v", err))
	}
	// The adoption step's own line is the decision, reason and file; the week's
	// line is that decision under the weekly run's name. The holdout's first-round
	// flags come from the landing record, and the rule is the stronger one.
	var decision bytes.Buffer
	adopt := c
	adopt.Out = &decision
	adopt.Embedder = embedder
	// Off, the key leaves the weekly adoption as it was: the rank rule on the day's
	// proposal. On, the stronger rule decides.
	rule, firstRound := storypoints.Adopt, false
	if c.StoryPointsAutoAdopt {
		rule, firstRound = storypoints.AdoptAuto, true
	}
	written, adoptErr := adopt.decideStoryPointsWrite(ctx, real, env, rule, firstRound)
	// An adoption is logged even when a later step of it failed, since the weights
	// were written; an unlogged adoption would never be checked.
	if written.adopted {
		if err := c.appendStoryPointsAdoption(env, storyPointsAdoptionsPath(real.Town), storyPointsAdoption{
			Event: "adopted", At: now, Version: written.version, Previous: written.previous,
		}); err != nil {
			adoptErr = errors.Join(adoptErr, fmt.Errorf("the adoption of %s is not logged, so it is not checked: %w", written.version, err))
		}
	}
	// A refusal is logged as the week's other outcome, carrying the rule's reason, so the
	// reader and the attention item see every week the weights were left alone. The
	// receipt the decision returned is kept in the error, as the adoption's is.
	if written.refused {
		if err := c.appendStoryPointsAdoption(env, storyPointsAdoptionsPath(real.Town), storyPointsAdoption{
			Event: "refused", At: now, Reason: written.reason,
		}); err != nil {
			adoptErr = errors.Join(adoptErr, fmt.Errorf("the refusal is not logged: %w", err))
		}
	}
	if adoptErr != nil {
		return c.weeklyFailure(env, real.Extract.OutDir, stampPath, now, adoptErr)
	}
	if err := c.recordStoryPointsWeeklyRun(stampPath, now); err != nil {
		return err
	}
	return errors.Join(c.compactStoryPointsLog(real.Town, trained, now), c.clearStoryPointsWeeklyFailed(stampPath),
		c.receipt("story points weekly: %s",
			strings.TrimPrefix(strings.TrimSpace(decision.String()), storyPointsAdoptReceipt)))
}

// writeStoryPointsWeeklyProgress writes the cache's hits, misses and path to
// Progress; the write is the line's only report, so it is an error (gt-tibj01).
func (c Commands) writeStoryPointsWeeklyProgress(cachePath string, cached *storypoints.CachedEmbedder) error {
	hits, misses := cached.Stats()
	_, err := fmt.Fprintf(c.Progress, "story points weekly: embeddings hits=%d misses=%d cache=%s\n", hits, misses, cachePath)
	return err
}

// compactStoryPointsLog compacts the estimate log once the week's decision is
// recorded, dropping the superseded records older than 14 days, and prints the
// result to Progress. A compaction that fails is printed, not returned: the
// decision stands. Each run appends a record to the compactions log, and an append
// that fails is printed too. Only a Progress write that fails is returned.
func (c Commands) compactStoryPointsLog(town string, trained trainCounts, now time.Time) error {
	start := c.now()
	res, err := estlog.Compact(town, now.Add(-14*24*time.Hour), now)
	rec := storyPointsCompaction{At: now, Milliseconds: c.now().Sub(start).Milliseconds()}
	if err != nil {
		rec.Error = err.Error()
	} else {
		rec.BytesBefore, rec.BytesAfter, rec.LinesBefore, rec.LinesAfter = res.BytesBefore, res.BytesAfter, res.LinesBefore, res.LinesAfter
		rec.Dropped, rec.HeapPeak = len(res.Dropped), res.HeapPeak
	}
	appended := c.appendStoryPointsCompaction(town, rec)
	if err != nil {
		return errors.Join(appended, c.progressLine("story points weekly: estimate log not compacted: %v", err))
	}
	summary := fmt.Sprintf("story points weekly: estimate log compacted: bytes %d -> %d, lines %d -> %d, dropped %d, took %d ms, heap peak %d",
		res.BytesBefore, res.BytesAfter, res.LinesBefore, res.LinesAfter, len(res.Dropped), rec.Milliseconds, res.HeapPeak)
	if len(res.Dropped) == 0 {
		return errors.Join(appended, c.progressLine("%s, no pre-compact file", summary))
	}
	// estlog keeps the replaced log as <log>.pre-compact-<UTC stamp of the run>.
	pre := filepath.Base(estlog.Path(town)) + ".pre-compact-" + now.UTC().Format("20060102T150405")
	logged, _, err := estlog.Read(town)
	if err != nil {
		return errors.Join(appended, c.progressLine("%s, pre-compact file %s, the current-text count is not known: %v", summary, pre, err))
	}
	latest := make(map[string]string, len(logged))
	for _, r := range logged {
		latest[r.BeadID] = r.DescriptionHash
	}
	current := 0
	for _, d := range res.Dropped {
		if h, read := trained.textHashes[d.BeadID]; read && d.DescriptionHash == h && latest[d.BeadID] != h {
			current++
		}
	}
	return errors.Join(appended, c.progressLine("%s, pre-compact file %s, dropped with the current text %d", summary, pre, current))
}

// storyPointsCompaction is one line of compactions.jsonl: a run's compaction, or its error.
type storyPointsCompaction struct {
	At           time.Time `json:"at"`
	Milliseconds int64     `json:"ms"`
	BytesBefore  int       `json:"bytes_before"`
	BytesAfter   int       `json:"bytes_after"`
	LinesBefore  int       `json:"lines_before"`
	LinesAfter   int       `json:"lines_after"`
	Dropped      int       `json:"dropped"`
	HeapPeak     uint64    `json:"heap_peak"`
	Error        string    `json:"error,omitempty"`
}

// appendStoryPointsCompaction appends rec to the compactions log; a failure is printed, not returned.
func (c Commands) appendStoryPointsCompaction(town string, rec storyPointsCompaction) error {
	path := filepath.Join(filepath.Dir(storypoints.RuntimeWeightsPath(town)), "compactions.jsonl")
	if err := appendJSONLine(path, rec); err != nil {
		return c.progressLine("story points weekly: compaction record not written: %v", err)
	}
	return nil
}

// appendJSONLine appends v as one JSON line to the file at path, creating the file.
func appendJSONLine(path string, v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	return errors.Join(err, f.Close())
}

// progressLine writes one line to Progress, as receipt writes one to Out.
func (c Commands) progressLine(format string, args ...any) error {
	_, err := fmt.Fprintf(c.Progress, format+"\n", args...)
	return err
}

// weeklyFailure is the weekly run's line and error for a retrain or adoption that
// failed. The failures the next hour can meet differently (weeklyRetryable)
// leave the week unspent. A day's extract that has not run yet is the expected
// wait for it only while the previous day's extract is under the metrics root
// (extractRanYesterday): the line says the next hour tries again and the failure
// is not part of the returned error, so the hour exits 0 through the hours before
// the day's extract. Once the previous day's table is missing as well, the
// extract has not run for a day, which is the fault this wait would otherwise
// hide: the failure is returned and the line says the wait is over. An embedder
// that did not answer, a bead-store read that timed out, and a previous day's
// extract that could not be checked are returned too, so the hour exits
// non-zero rather than reporting a run that
// retrained nothing as a success. Any other failure spends the week: it is
// recorded as the week's last run, returned to the hour, and the line names the
// failure and says the week is spent. The failure is written beside the stamp,
// so the next read knows which step spent the week; a failure file that cannot
// be written is joined to the error and leaves the line and the week as they
// were. A week that cannot be recorded stays open, so the next hour tries
// again, and the error says so. The wait's line is the only report of it, so
// a line that cannot be written is returned; the other lines' write errors
// are joined to their failures, so neither is lost.
func (c Commands) weeklyFailure(env Env, outDir, stampPath string, now time.Time, err error) error {
	failure := fmt.Errorf("story points weekly: failed: %w", err)
	if weeklyRetryable(err) {
		var noExtract errNoExtract
		if errors.As(err, &noExtract) {
			ranYesterday, lerr := extractRanYesterday(env, outDir)
			if lerr != nil {
				return errors.Join(failure, lerr,
					c.receipt("%v; the extract that ran yesterday could not be checked, so this is not read as the day's lateness", failure))
			}
			if ranYesterday {
				return c.receipt("story points weekly: waiting: %v; the next hour tries again", err)
			}
			return errors.Join(failure,
				c.receipt("%v; the previous day has no extract either, so the wait is over", failure))
		}
		return errors.Join(failure, c.receipt("%v; the next hour tries again", failure))
	}
	if rerr := c.recordStoryPointsWeeklyRun(stampPath, now); rerr != nil {
		return errors.Join(failure, fmt.Errorf("the week could not be spent: %w", rerr),
			c.receipt("%v; the week could not be recorded, so the next hour tries again", failure))
	}
	// A failed write is joined, so the hour exits on both failures.
	fwerr := c.recordStoryPointsWeeklyFailed(stampPath, now, err)
	return errors.Join(failure, fwerr,
		c.receipt("%v; the week is spent, the next run is in %s", failure, StoryPointsWeeklyEvery))
}

// now is the clock the weekly run reads: Now when the caller set one, the wall
// clock otherwise.
func (c Commands) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// storyPointsWeeklyStampPath is the file recording the week's last decision,
// beside the runtime weights in the town's story-points state. The town must be
// named: with no town the runtime path is empty, and the stamp would land in the
// process's own directory.
func storyPointsWeeklyStampPath(town string) string {
	return filepath.Join(filepath.Dir(storypoints.RuntimeWeightsPath(town)), storyPointsWeeklyStampName)
}

// storyPointsWeeklyLastRun reads the time the weekly run last reached a decision.
// No file is no run yet, which is due. A file that cannot be read, or that does
// not hold one RFC3339 time, is an error: the run refuses rather than retraining
// on a guess about when it last ran. The file's content is not quoted back, only
// its name, since nothing but this run writes it.
func storyPointsWeeklyLastRun(env Env, path string) (time.Time, error) {
	data, err := env.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("story points weekly: read the last run %s: %w", path, err)
	}
	last, err := time.Parse(time.RFC3339, strings.TrimSpace(string(data)))
	if err != nil {
		return time.Time{}, fmt.Errorf("story points weekly: the last run %s does not hold an RFC3339 time", path)
	}
	return last, nil
}

// recordStoryPointsWeeklyRun stores now as the week's last decision. A decision
// the run cannot record fails it: the next hour would otherwise retrain and
// adopt the same proposal again, adding a version each hour it could not write.
func (c Commands) recordStoryPointsWeeklyRun(stampPath string, now time.Time) error {
	dir := filepath.Dir(stampPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("story points weekly: create %s: %w", dir, err)
	}
	if err := c.storyPointsStore.withHost().Write(dir, filepath.Base(stampPath), func(w io.Writer) error {
		_, err := io.WriteString(w, now.Format(time.RFC3339)+"\n")
		return err
	}); err != nil {
		return fmt.Errorf("story points weekly: record the last run in %s: %w", stampPath, err)
	}
	return nil
}

// recordStoryPointsWeeklyFailed writes the failure of a run that spent the week
// beside the stamp: the time the week was spent and the error's first line, the
// part that names the step. It records a failure rather than the week's
// decision, so it is written after recordStoryPointsWeeklyRun; a failure to
// write it is returned for the caller to join to the failure it already has.
func (c Commands) recordStoryPointsWeeklyFailed(stampPath string, now time.Time, err error) error {
	dir := filepath.Dir(stampPath)
	if mkerr := os.MkdirAll(dir, 0o755); mkerr != nil {
		return fmt.Errorf("story points weekly: create %s: %w", dir, mkerr)
	}
	line, _, _ := strings.Cut(err.Error(), "\n")
	if werr := c.storyPointsStore.withHost().Write(dir, storyPointsWeeklyFailedName, func(w io.Writer) error {
		_, werr := io.WriteString(w, now.Format(time.RFC3339)+"\n"+line+"\n")
		return werr
	}); werr != nil {
		return fmt.Errorf("story points weekly: record the failure in %s: %w",
			filepath.Join(dir, storyPointsWeeklyFailedName), werr)
	}
	return nil
}

// clearStoryPointsWeeklyFailed removes weekly.failed beside the stamp once a run
// completes with a decision, so a recovered town stops showing the failure an
// earlier spent week left. No file is no failure to clear. A file that cannot be
// removed is returned: the week is already spent, and the error says so, since
// the failure would otherwise keep showing on a run that succeeded.
func (c Commands) clearStoryPointsWeeklyFailed(stampPath string) error {
	path := filepath.Join(filepath.Dir(stampPath), storyPointsWeeklyFailedName)
	if err := c.storyPointsStore.withHost().Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("story points weekly: the week is spent, but the failure in %s could not be cleared: %w", path, err)
	}
	return nil
}

// runReport is main's report step: the digest rebuilt from the day's extract,
// with the receipt naming the file it wrote.
func (c Commands) runReport(real RealTown, env Env) error {
	path, err := WriteReport(env, real)
	if err != nil {
		return err
	}
	return c.receipt("report: %s", path)
}

// receipt writes one receipt line to the command's Out, and reports a write
// that failed rather than losing it: a receipt nobody read is a run whose
// output the operator never saw.
func (c Commands) receipt(format string, args ...any) error {
	_, err := fmt.Fprintf(c.Out, format+"\n", args...)
	return err
}

// WriteReport is the report command: the digest rebuilt from the extract
// LoadResult reads back, returned as the path written.
func WriteReport(env Env, real RealTown) (string, error) {
	result, err := LoadResult(env, real.Extract.OutDir)
	if err != nil {
		return "", err
	}
	return Report(env, ReportInput{
		OutDir:  real.Extract.OutDir,
		DocsDir: real.DocsDir,
		Today:   real.Extract.Today,
		Weekly:  result.Weekly,
		Footer:  result.Footer,
	})
}

// WriteMangoSection is the mango command: the findings section rendered into
// outDir and returned. An empty binary is a host without mango, which the
// section says and still writes.
func WriteMangoSection(ctx context.Context, env Env, outDir, binary string, o MangoSectionOptions) (string, error) {
	text, err := MangoSection(ctx, env, outDir, binary, o)
	if err != nil {
		return "", err
	}
	if err := writeText(outDir, reportMangoName, text); err != nil {
		return "", err
	}
	return text, nil
}

// WriteBacktest is the backtest command: the weekly metrics backtested against
// docsDir's regime events and the operator's answers, written into outDir and
// returned.
func WriteBacktest(env Env, outDir, docsDir string) (string, error) {
	if env.ReadFile == nil {
		return "", errors.New("write backtest: Env.ReadFile is unset")
	}
	result, err := LoadResult(env, outDir)
	if err != nil {
		return "", err
	}
	events, answers := ReadBacktestInputs(env, docsDir)
	summary := readMangoSummary(env, filepath.Join(outDir, mangoSummaryName))
	text, err := BacktestSection(backtestRows(result.Weekly), events, ReplicatedFromSummary(summary), answers)
	if err != nil {
		return "", err
	}
	if err := writeText(outDir, reportBacktestName, text); err != nil {
		return "", err
	}
	return text, nil
}

// writeText writes text and a trailing newline as dir/name, atomically.
func writeText(dir, name, text string) error {
	if err := writeAtomic(dir, name, func(w io.Writer) error {
		_, err := io.WriteString(w, text+"\n")
		return err
	}); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// backtestRows is []WeeklyMetrics as the backtest reads it: every weekly column
// except the labels, a figure or count the week has a value for, and nothing for
// one it does not.
func backtestRows(weekly []WeeklyMetrics) []WeeklyRow {
	out := make([]WeeklyRow, 0, len(weekly))
	for _, m := range weekly {
		row := WeeklyRow{Week: m.Week, Rig: m.Rig, Thin: m.Thin, Values: make(map[string]float64, len(WeeklyColumns))}
		for _, column := range WeeklyColumns {
			switch column {
			case "week", "rig", "thin", "dominant_model":
				continue
			}
			if v, ok := weeklyFigure(m, column); ok {
				if v != nil {
					row.Values[column] = *v
				}
				continue
			}
			if count, ok := weeklyCount(m, column); ok {
				row.Values[column] = float64(count)
			}
		}
		out = append(out, row)
	}
	return out
}

// readMangoSummary reads mango-summary.json and names no target when the file is
// missing or does not parse, so a backtest still runs after a mango step that
// wrote nothing.
func readMangoSummary(env Env, path string) map[string]MangoSummary {
	summary := map[string]MangoSummary{}
	data, err := env.ReadFile(path)
	if err != nil {
		return summary
	}
	if err := json.Unmarshal(data, &summary); err != nil {
		// A file that does not parse is no targets, whatever it decoded before
		// it failed: a half-read summary is not one the backtest may read.
		return map[string]MangoSummary{}
	}
	return summary
}

// MangoLookup is FindMango's environment: the override, the binaries the town
// and PATH hold, and the platform the binary has to run on, so a case answers
// without the host's.
type MangoLookup struct {
	// Getenv reads MANGO_BIN; nil is the process's environment.
	Getenv func(string) string
	// Exists reports whether a binary is at path; nil is the host's filesystem.
	Exists func(string) bool
	// LookPath finds mango on PATH; nil is the host's PATH.
	LookPath func(string) (string, error)
	// ReadHead reads the first bytes of the file at path, enough for its format
	// magic; nil reads the host's file.
	ReadHead func(path string) ([]byte, error)
	// GOOS and GOARCH name the platform the binary runs on; empty is the host's.
	GOOS   string
	GOARCH string
}

// OSMangoLookup is MangoLookup over the process's environment, PATH and files.
func OSMangoLookup() MangoLookup {
	return MangoLookup{Getenv: os.Getenv, Exists: hostExists, LookPath: exec.LookPath, ReadHead: hostReadHead}
}

// withDefaults fills each seam the lookup left unset with the host's, so a
// caller that supplies only what it controls still resolves against the host.
func (l MangoLookup) withDefaults() MangoLookup {
	host := OSMangoLookup()
	if l.Getenv == nil {
		l.Getenv = host.Getenv
	}
	if l.Exists == nil {
		l.Exists = host.Exists
	}
	if l.LookPath == nil {
		l.LookPath = host.LookPath
	}
	if l.ReadHead == nil {
		l.ReadHead = host.ReadHead
	}
	if l.GOOS == "" {
		l.GOOS = runtime.GOOS
	}
	if l.GOARCH == "" {
		l.GOARCH = runtime.GOARCH
	}
	return l
}

// FindMango resolves the mango binary, in order: MANGO_BIN as given; the binary
// built for the platform in the town's runtime; the legacy binary a town built
// before the per-platform directories; mango on PATH. The legacy and PATH hits
// are skipped when their header is a binary of another OS or cannot be read,
// since a Mac binary in a linux container fails to start and a header nobody
// can read names no platform at all. "" when there is none.
func FindMango(town string, lookup MangoLookup) string {
	lookup = lookup.withDefaults()
	if bin := lookup.Getenv(mangoBinEnv); bin != "" {
		return bin
	}
	if platform := mangoPlatformBin(town, lookup.GOOS, lookup.GOARCH); lookup.Exists(platform) {
		return platform
	}
	legacy := filepath.Join(town, ".runtime", "metrics", "bin", "mango")
	if lookup.Exists(legacy) && lookup.runsHere(legacy) {
		return legacy
	}
	path, err := lookup.LookPath("mango")
	if err != nil || !lookup.runsHere(path) {
		return ""
	}
	return path
}

// runsHere reports whether the binary at path can run on the lookup's
// platform: false when its header is a known format of another OS, and false
// when the header cannot be read at all, since a binary whose platform is
// unknown is not taken for this one. A header in no known format is returned,
// so the binary's own exec error is the one that surfaces.
func (l MangoLookup) runsHere(path string) bool {
	head, err := l.ReadHead(path)
	if err != nil {
		return false
	}
	owner, known := binaryOwner(head)
	return !known || owner == l.GOOS
}

// machOMagic is the first four bytes of a Mach-O binary, in either byte order,
// and of a universal (fat) Mach-O file. The fat magic is also the Java class
// magic, so a file that starts with it is read as Mach-O.
var machOMagic = [][]byte{
	{0xfe, 0xed, 0xfa, 0xce},
	{0xfe, 0xed, 0xfa, 0xcf},
	{0xce, 0xfa, 0xed, 0xfe},
	{0xcf, 0xfa, 0xed, 0xfe},
	{0xca, 0xfe, 0xba, 0xbe},
}

// binaryOwner names the OS a binary's header belongs to: ELF is linux and
// Mach-O is darwin. known is false for any other header.
func binaryOwner(head []byte) (goos string, known bool) {
	if bytes.HasPrefix(head, []byte("\x7fELF")) {
		return "linux", true
	}
	for _, magic := range machOMagic {
		if bytes.HasPrefix(head, magic) {
			return "darwin", true
		}
	}
	return "", false
}

// mangoPlatformBin is the binary built for goos and goarch in the town's runtime.
func mangoPlatformBin(town, goos, goarch string) string {
	return filepath.Join(town, ".runtime", "metrics", "bin", goos+"-"+goarch, "mango")
}

// PlatformMangoBin is the binary this process builds and runs: the town's
// runtime directory for the host's platform.
func PlatformMangoBin(town string) string {
	return mangoPlatformBin(town, runtime.GOOS, runtime.GOARCH)
}

// hostExists reports whether path exists.
func hostExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// hostReadHead reads the first four bytes of path, the length of every magic
// binaryOwner knows. A file shorter than that returns what it holds.
func hostReadHead(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	head := make([]byte, 4)
	n, err := io.ReadFull(f, head)
	if cerr := f.Close(); cerr != nil && err == nil {
		return nil, cerr
	}
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return head[:n], nil
}

// firstLine is s up to its first newline.
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
