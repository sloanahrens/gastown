package daemon

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/sweeprunner"
	"github.com/steveyegge/gastown/internal/tiersweep"
)

// budget stage's own budget: a full unit-tier run takes minutes.
const tierSweepBudgetBudget = 30 * time.Minute

// tierBudgetExcerptLines and tierBudgetExcerptBytes bound the failed budget
// check's logged failure excerpt so one failed check cannot log its whole log.
const (
	tierBudgetExcerptLines = 40
	tierBudgetExcerptBytes = 8 * 1024
)

// StartTierSweepBudget starts the daily budget check on its own goroutine, one
// run at a time; a start while one runs logs a line and returns. The step runs
// under the daemon's context and a panic in it is recovered. The
// step is resolved at start through the budget seam when a test installed one.
func (d *Daemon) StartTierSweepBudget(rig, sha string) {
	if !d.tierSweepBudgetRunning.CompareAndSwap(false, true) {
		d.logger.Printf("tier_sweep: the previous budget check is still running, so this one is skipped")
		return
	}
	run := d.tierSweepSeams.budget
	if run == nil {
		run = d.TierSweepBudgetStep
	}
	d.tierSweepBudgetCycles.Add(1)
	go func() {
		defer d.tierSweepBudgetCycles.Done()
		defer d.tierSweepBudgetRunning.Store(false)
		// Registered last so the panic is recorded before the guard is freed.
		defer d.recoverPatrolPanic("tier_sweep_budget")
		ctx := d.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		run(ctx, rig, sha)
	}()
}

// tierSweepBudgetCyclesDone returns a channel closed once every budget check
// goroutine the step has started has finished. A test waits on it under a
// bound: a bare WaitGroup.Wait has none, and a check that never ended would
// hang the run.
func (d *Daemon) tierSweepBudgetCyclesDone() <-chan struct{} {
	done := make(chan struct{})
	go func() {
		d.tierSweepBudgetCycles.Wait()
		close(done)
	}()
	return done
}

// TierSweepBudgetStep runs gastown's daily time-budget check through the sweep
// runner, writes the judged record beside the rig's sweep record, and files
// the beads for its confirmed overruns. Only rig gastown, a due check, and an
// off-host runner run it; an unreadable record is replaced with one naming the
// read failure and the check goes on as due, and a stage that never ran, a
// context that ended, or a record that could not be written files nothing.
// Off-host the Job runs at class gt-ci with the sweep's requests, below the
// gate runner's gt-ci-gate, and takes no gates' CPU: their requests are
// reserved by the scheduler and this Job's are small.
//
// The overruns are judged from the check's own log (tiersweep.BudgetLogName),
// never the runner result; a log that cannot be read or is empty is recorded
// unreadable whatever the exit code and keeps the earlier CPU runs. A non-zero
// exit that read no overrun logs the log's failure excerpt and names its
// failing line in Unreadable.
func (d *Daemon) TierSweepBudgetStep(ctx context.Context, rig, sha string) {
	if rig != "gastown" {
		return
	}
	path := filepath.Join(filepath.Dir(tierSweepStatePath(d.config.TownRoot, rig)), "gastown-budget.json")
	prev, err := tiersweep.ReadBudgetRecord(path)
	if err != nil {
		d.logger.Printf("tier_sweep: %s: budget record unreadable: %v; writing a fresh record", rig, err)
		if werr := tiersweep.WriteBudgetRecord(path, tiersweep.BudgetRecord{Unreadable: err.Error()}); werr != nil {
			d.logger.Printf("tier_sweep: %s: writing the budget record: %v", rig, werr)
		}
	}
	if !prev.Due(sha, d.clk().Now()) {
		return
	}
	st := tierSweepStage{tiers: []string{tiersweep.TierBudget}, budget: tierSweepBudgetBudget, slot: true, rig: rig, tested: sha}
	spec, offHost, err := d.tierSweepRunnerSpec(st)
	if err != nil {
		d.logger.Printf("tier_sweep: %s: the budget stage's runner cannot be rendered: %v; running nothing", rig, err)
		return
	} else if !offHost {
		d.logger.Printf("tier_sweep: %s: no sweep runner configured to take the budget stage off host; running nothing", rig)
		return
	}
	// Off-host the runner checks the tree out from the bare repository, not dir.
	res := d.tierSweepRunStage(ctx, "", st)
	if ctx.Err() != nil || !res.ran {
		d.logger.Printf("tier_sweep: %s: budget stage did not run; no record written", rig)
		return
	}
	root := filepath.Dir(filepath.Dir(spec.OutDir))
	data, rerr := sweeprunner.ReadRunLog(root, spec.Rig, spec.RunID, tiersweep.BudgetLogName)
	var rec tiersweep.BudgetRecord
	switch {
	case rerr != nil:
		d.logger.Printf("tier_sweep: %s: budget log not read: %v", rig, rerr)
		rec.Unreadable = fmt.Sprintf("budget log not read: %v", rerr)
	case len(data) == 0:
		d.logger.Printf("tier_sweep: %s: budget log not read: empty", rig)
		rec.Unreadable = "budget log not read: empty"
	default:
		text := string(data)
		rec = tiersweep.JudgeBudget(text, res.exitCode, prev)
		if res.exitCode != 0 && len(rec.Over) == 0 {
			lines := strings.Split(strings.TrimRight(land.FailureExcerpt(text, tierBudgetExcerptLines), "\n"), "\n")
			if line := tierBudgetExcerpt(d, rig, lines); line != "" {
				rec.Unreadable += "; " + line
			}
		}
	}
	// A run whose log was not read yields no history, so keep the earlier runs.
	if len(rec.Runs) == 0 {
		rec.Runs = prev.Runs
	}
	rec.At, rec.SHA = d.clk().Now(), sha
	rec.Unreadable = tierSweepScrubCause(rec.Unreadable)
	if err := tiersweep.WriteBudgetRecord(path, rec); err != nil {
		d.logger.Printf("tier_sweep: %s: writing the budget record: %v", rig, err)
		return
	}
	tierSweepBudgetLog(d, rig, sha, res.exitCode, rec)
	d.FileTierBudgetBeads(d.tierSweepBeads(rig), rec)
}

// tierSweepBudgetLog logs a written budget record's verdict, its judged load
// factor and every overrun it holds; an excused overrun says it was excused by
// load, and an unread record with no overrun logs "no verdict", never a count.
func tierSweepBudgetLog(d *Daemon, rig, sha string, exitCode int, rec tiersweep.BudgetRecord) {
	confirmed := 0
	for _, o := range rec.Over {
		if o.Confirmed {
			confirmed++
		}
	}
	verdict := fmt.Sprintf("%d over, %d confirmed", len(rec.Over), confirmed)
	if rec.Unreadable != "" && len(rec.Over) == 0 {
		verdict = "no verdict"
	}
	unreadable := ""
	if rec.Unreadable != "" {
		unreadable = "; unreadable: " + rec.Unreadable
	}
	d.logger.Printf("tier_sweep: %s: budget check %s finished (exit %d): %s%s",
		rig, shortSHA(sha), exitCode, verdict, unreadable)
	if rec.Compared > 0 {
		d.logger.Printf("tier_sweep: %s: budget load factor %.2f from %d packages", rig, rec.Factor, rec.Compared)
	}
	for _, o := range rec.Over {
		firm, conf := "reported only", "not confirmed"
		if o.Firm {
			firm = "firm"
		}
		if o.Excused {
			conf = "excused by load"
		} else if o.Confirmed {
			conf = "confirmed"
		}
		d.logger.Printf("tier_sweep: %s: budget over: %s %s %gs, %s, %s", rig, o.Package, o.Kind, o.Seconds, firm, conf)
	}
}

// tierBudgetExcerpt logs a failed budget check's scrubbed failure excerpt,
// counting each whole log message toward tierBudgetExcerptBytes and stopping
// before the line that would pass it with one cut notice; the logger's own
// date stamp is not counted. It returns the scrubbed line Unreadable names: the
// first failing-test or panic line, else the first FAIL line, else the last
// line that is not only white space and not an exit status.
func tierBudgetExcerpt(d *Daemon, rig string, lines []string) string {
	var marker, fail, last string
	prefix := fmt.Sprintf("tier_sweep: %s: budget check failure excerpt: ", rig)
	var msgs []string
	for _, line := range lines {
		if t := strings.TrimLeft(line, " "); marker == "" && (strings.HasPrefix(t, "--- FAIL:") || strings.HasPrefix(t, "panic: ")) {
			marker = line
		}
		if strings.HasPrefix(line, "FAIL") && fail == "" {
			fail = line
		}
		if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, "exit status") {
			last = line
		}
		if line != "" {
			msgs = append(msgs, prefix+tierSweepScrubCause(line))
		}
	}
	cutMsg := fmt.Sprintf("tier_sweep: %s: budget check failure excerpt was cut at %d KiB; the rest was not logged", rig, tierBudgetExcerptBytes/1024)
	used, n := 0, 0
	for n < len(msgs) && used+len(msgs[n])+1 <= tierBudgetExcerptBytes {
		used += len(msgs[n]) + 1
		n++
	}
	cut := n < len(msgs)
	for n > 0 && cut && used+len(cutMsg)+1 > tierBudgetExcerptBytes {
		n--
		used -= len(msgs[n]) + 1
	}
	for _, msg := range msgs[:n] {
		d.logger.Print(msg)
	}
	if cut {
		d.logger.Print(cutMsg)
	}
	for _, chosen := range []string{marker, fail, last} {
		if chosen != "" {
			return tierSweepScrubCause(chosen)
		}
	}
	return ""
}
