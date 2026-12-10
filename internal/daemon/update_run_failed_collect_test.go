package daemon

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/update"
)

// failedRunState is a run that ended failed at its install step, with no rollback.
func failedRunState() update.State {
	return update.State{
		Target:  update.Target{SHA: "3333333333333333333333333333333333333333"},
		Steps:   []update.StepRecord{{Name: update.StepInstall, Result: update.ResultFailed, Detail: "the image swap exited 1"}},
		Current: update.StepInstall,
		Outcome: update.OutcomeFailed,
	}
}

// TestUpdateRunFailedIsCollected holds a failed run to one item, keyed by the
// target sha, whose summary names the failed step and its detail.
func TestUpdateRunFailedIsCollected(t *testing.T) {
	t.Parallel()
	d, _, _, _ := newUpdateTriggerTestDaemon(t, &config.UpdateConfig{Enabled: true})
	require.NoError(t, (&update.Store{Dir: update.Dir(d.config.TownRoot)}).Write(failedRunState()))

	items, err := (&attentionSources{d: d}).collectUpdateRunFailed(context.Background())
	require.NoError(t, err)
	require.Len(t, items, 1, "a failed run raises one item")
	assert.Equal(t, attention.KindUpdateRunFailed, items[0].Kind)
	assert.Equal(t, "update-run-failed:333333333333", items[0].Key, "the item is keyed by the target sha")
	assert.Contains(t, items[0].Summary, string(update.StepInstall), "the summary names the failed step")
	assert.Contains(t, items[0].Summary, "the image swap exited 1", "the summary carries the step's detail")
}

// TestUpdateRunFailedRaisesNothingForOtherRuns holds the collector to the runs
// that raise no item: no state, a run that ended ok, and a failed run that
// rolled back (its rolled-back item covers it).
func TestUpdateRunFailedRaisesNothingForOtherRuns(t *testing.T) {
	t.Parallel()
	ok := failedRunState()
	ok.Outcome, ok.Steps = update.OutcomeOK, nil
	rolled := failedRunState()
	rolled.Rollback = &update.RollbackRecord{Check: update.CheckRegistryTag}
	for _, tt := range []struct {
		name  string
		state *update.State
	}{
		{"no run has written state", nil},
		{"a run that ended ok", &ok},
		{"a failed run that rolled back", &rolled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, _, _, _ := newUpdateTriggerTestDaemon(t, &config.UpdateConfig{Enabled: true})
			if tt.state != nil {
				require.NoError(t, (&update.Store{Dir: update.Dir(d.config.TownRoot)}).Write(*tt.state))
			}
			items, err := (&attentionSources{d: d}).collectUpdateRunFailed(context.Background())
			require.NoError(t, err)
			assert.Empty(t, items)
		})
	}
}

// TestUpdateRunFailedFailsOnAnUnreadableState holds an unreadable state to a
// failed collection, so the previous tick's item is kept.
func TestUpdateRunFailedFailsOnAnUnreadableState(t *testing.T) {
	t.Parallel()
	d, _, _, _ := newUpdateTriggerTestDaemon(t, &config.UpdateConfig{Enabled: true})
	store := update.Store{Dir: update.Dir(d.config.TownRoot)}
	require.NoError(t, os.MkdirAll(store.Dir, 0o700))
	require.NoError(t, os.WriteFile(store.Path(), []byte("{not json"), 0o600))

	items, err := (&attentionSources{d: d}).collectUpdateRunFailed(context.Background())
	assert.Error(t, err, "an unreadable state must fail the collection")
	assert.Empty(t, items)
}

// TestUpdateRunFailedCollectorIsRegistered holds the production table to one
// collector of this kind, and the owns predicate to this kind's keyed items.
func TestUpdateRunFailedCollectorIsRegistered(t *testing.T) {
	t.Parallel()
	d, _, _, _ := newUpdateTriggerTestDaemon(t, &config.UpdateConfig{Enabled: true})
	var found []attentionCollector
	for _, c := range (&attentionSources{d: d}).collectors() {
		if c.kind == attention.KindUpdateRunFailed {
			found = append(found, c)
		}
	}
	require.Len(t, found, 1, "the failed-run kind has one collector")
	assert.NotNil(t, found[0].collect)
	assert.NotNil(t, found[0].owns, "a failed read must keep only this kind's items")

	own := attention.UpdateRunFailedItem("111111111111", "failed", "install", "the image swap exited 1")
	assert.True(t, updateRunFailedOwned(own))
	assert.False(t, updateRunFailedOwned(attention.Item{Kind: attention.KindUpdateRolledBack, Key: "update-run-failed:1"}))
	assert.False(t, updateRunFailedOwned(attention.Item{Kind: attention.KindUpdateRunFailed, Key: "other:1"}))
}
