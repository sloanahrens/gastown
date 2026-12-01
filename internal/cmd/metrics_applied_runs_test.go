package cmd

import (
	"reflect"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/metrics"
	"github.com/steveyegge/gastown/internal/update"
)

// appliedRunsAt is the install step's end in every line below.
var appliedRunsAt = time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)

// appliedRunsLine is a finished run from from onto to whose install ended at
// appliedRunsAt with result.
func appliedRunsLine(id, from, to string, result update.StepResult) update.HistoryLine {
	return update.HistoryLine{State: update.State{RunID: id,
		Target: update.Target{SHA: to, InstalledSHA: from},
		Steps:  []update.StepRecord{{Name: update.StepInstall, Result: result, EndedAt: appliedRunsAt}}}}
}

// A run is applied only when its install ended ok onto a commit the town was
// not already running; a rollback does not undo the install, and a run id that
// appears twice is judged by the line it wrote last.
func TestAppliedRunsCountsTheRunsWhoseInstallPutACommitInForce(t *testing.T) {
	t.Parallel()
	applied := metrics.AppliedRun{RunID: "run-a", BeforeSHA: "aaa111", SHA: "bbb222", InstalledAt: appliedRunsAt}
	mk := func(to string, result update.StepResult) update.HistoryLine {
		return appliedRunsLine("run-a", "aaa111", to, result)
	}
	rolledBack := mk("bbb222", update.ResultOK)
	rolledBack.Rollback = &update.RollbackRecord{Check: update.CheckVersion}
	noInstall := mk("bbb222", update.ResultOK)
	noInstall.Steps = nil
	tests := []struct {
		name  string
		lines []update.HistoryLine
		want  []metrics.AppliedRun
	}{
		{"install ok onto a new commit", []update.HistoryLine{mk("bbb222", update.ResultOK)}, []metrics.AppliedRun{applied}},
		{"install skipped", []update.HistoryLine{mk("bbb222", update.ResultSkipped)}, []metrics.AppliedRun{}},
		{"install failed", []update.HistoryLine{mk("bbb222", update.ResultFailed)}, []metrics.AppliedRun{}},
		{"the target is the commit already installed",
			[]update.HistoryLine{appliedRunsLine("run-a", "bbb222", "bbb222", update.ResultOK)},
			[]metrics.AppliedRun{}},
		{"rolled back after the install", []update.HistoryLine{rolledBack}, []metrics.AppliedRun{applied}},
		{"no install step", []update.HistoryLine{noInstall}, []metrics.AppliedRun{}},
		{"two lines for one run id, the newer ok",
			[]update.HistoryLine{mk("bbb222", update.ResultOK), mk("ccc333", update.ResultOK)},
			[]metrics.AppliedRun{applied}},
		{"two lines for one run id, the newer failed",
			[]update.HistoryLine{mk("bbb222", update.ResultFailed), mk("ccc333", update.ResultOK)},
			[]metrics.AppliedRun{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := appliedRuns(tc.lines); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("appliedRuns = %#v, want %#v", got, tc.want)
			}
		})
	}
}
