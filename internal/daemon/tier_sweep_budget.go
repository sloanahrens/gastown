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

// StartTierSweepBudget starts the daily budget check on its own goroutine, one
// run at a time; a start while one runs logs a line and returns. The step runs
// under the daemon's context and a panic in it is recovered (gt-nvjkjl). The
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
// unreadable whatever the exit code. A non-zero exit that read no overrun logs
// the log's failure excerpt and names its first line in Unreadable.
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
	if !tiersweep.BudgetDue(prev.At, d.clk().Now()) {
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
			excerpt := land.FailureExcerpt(text, 4096)
			for _, line := range strings.Split(strings.TrimRight(excerpt, "\n"), "\n") {
				if line == "" {
					continue
				}
				d.logger.Printf("tier_sweep: %s: budget check failure excerpt: %s", rig, tierSweepScrubCause(line))
			}
			if first, _, _ := strings.Cut(excerpt, "\n"); first != "" {
				rec.Unreadable += "; " + tierSweepScrubCause(first)
			}
		}
	}
	rec.At, rec.SHA = d.clk().Now(), sha
	rec.Unreadable = tierSweepScrubCause(rec.Unreadable)
	if err := tiersweep.WriteBudgetRecord(path, rec); err != nil {
		d.logger.Printf("tier_sweep: %s: writing the budget record: %v", rig, err)
		return
	}
	d.FileTierBudgetBeads(d.tierSweepBeads(rig), rec)
}
