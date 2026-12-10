package daemon

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/steveyegge/gastown/internal/update"
)

// TestUpdateRunFailedItem holds the failed-run item to the runs that raise it,
// and the ones that do not (gt-yzu00m).
func TestUpdateRunFailedItem(t *testing.T) {
	t.Parallel()
	const sha, detail = "1111111111111111111111111111111111111111", "the image swap exited 1"
	for _, tt := range []struct {
		name    string
		outcome update.Outcome
		failed  update.StepName
		current update.StepName
		rolled  bool
		want    bool
	}{
		{"a failed run with a failed step", update.OutcomeFailed, update.StepInstall, update.StepRestart, false, true},
		{"an aborted run with no failed step", update.OutcomeAborted, "", update.StepDrain, false, true},
		{"a run that ended ok", update.OutcomeOK, "", update.StepLift, false, false},
		{"a run still running", update.OutcomeRunning, "", update.StepPlan, false, false},
		{"a partial run", update.OutcomePartial, "", update.StepVerify, false, false},
		{"an interrupted run", update.OutcomeInterrupted, "", update.StepInstall, false, false},
		{"a failed run that rolled back", update.OutcomeFailed, update.StepVerify, update.StepVerify, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st := update.State{Target: update.Target{SHA: sha}, Outcome: tt.outcome, Current: tt.current}
			if tt.failed != "" {
				st.Steps = []update.StepRecord{
					{Name: tt.failed, Result: update.ResultFailed, Detail: detail},
					{Name: update.StepRestart, Result: update.ResultFailed, Detail: "a later step also errored"},
				}
			}
			if tt.rolled {
				st.Rollback = &update.RollbackRecord{}
			}
			item, ok := updateRunFailedItem(st)
			require.Equal(t, tt.want, ok, "an item is raised only for a run it names")
			if !ok {
				require.Zero(t, item, "a run that raises no item returns none")
				return
			}
			wantStep, wantDetail := tt.failed, detail
			if tt.failed == "" {
				wantStep, wantDetail = tt.current, "unknown"
			}
			assert.Equal(t, "update-run-failed:"+sha[:12], item.Key, "the item is keyed by the target commit")
			for _, want := range []string{sha[:12], string(tt.outcome), string(wantStep), wantDetail} {
				assert.Contains(t, item.Summary, want, "the summary names what the run recorded")
			}
		})
	}
}
