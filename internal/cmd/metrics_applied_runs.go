package cmd

import (
	"github.com/steveyegge/gastown/internal/metrics"
	"github.com/steveyegge/gastown/internal/update"
)

// appliedRuns is the runs whose install put a commit in force, one per run id,
// for metrics.RecordAppliedRuns. lines are newest first, as update.ReadHistory
// returns them, so a run id that appears twice is judged by its first line,
// the one it wrote last. A run counts when its install step ended ok and its
// target sha differs from the sha installed before it, and it installed at
// that step's end. A rolled-back run still counts, because its install
// happened; a run with no install step installed nothing.
func appliedRuns(lines []update.HistoryLine) []metrics.AppliedRun {
	runs := make([]metrics.AppliedRun, 0, len(lines))
	seen := make(map[string]struct{}, len(lines))
	for _, line := range lines {
		if _, dup := seen[line.RunID]; dup {
			continue
		}
		seen[line.RunID] = struct{}{}
		step, ok := installStep(line.Steps)
		if !ok || step.Result != update.ResultOK || line.Target.SHA == line.Target.InstalledSHA {
			continue
		}
		runs = append(runs, metrics.AppliedRun{RunID: line.RunID,
			BeforeSHA: line.Target.InstalledSHA, SHA: line.Target.SHA, InstalledAt: step.EndedAt})
	}
	return runs
}

// installStep is the step the run's plan named install, and whether it has one.
func installStep(steps []update.StepRecord) (update.StepRecord, bool) {
	for _, step := range steps {
		if step.Name == update.StepInstall {
			return step, true
		}
	}
	return update.StepRecord{}, false
}
