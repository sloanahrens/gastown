package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestUpdateRollHeldTooLongWakes: a flag held past the pre-roll bound collects
// the held item naming holder and step, the roll is not launched, and the
// long-hold line is logged once across passes (gt-b3v1zz).
func TestUpdateRollHeldTooLongWakes(t *testing.T) {
	t.Parallel()

	r := newUpdateJobRig(t, &config.UpdateConfig{Enabled: true, Window: "03:00"})
	r.pairFor(t, r.commits[2], true, true)
	r.d.maintenanceGCRunning.Store(true)
	r.d.maintenanceFlagHolder.Store("gc cycle")
	r.d.maintenanceStep.Store("archive")
	// pass advances the clock, runs a roll trigger, and returns the collected items.
	pass := func(after time.Duration) []attention.Item {
		r.clock.Advance(after)
		r.d.triggerUpdate()
		items, err := (&attentionSources{d: r.d}).collectUpdateRollHeld(context.Background())
		require.NoError(t, err)
		return items
	}

	assert.Empty(t, pass(0), "a hold collected an item before the bound")
	assert.Empty(t, pass(updateMaintenanceBeforeRollBound-time.Minute), "a hold inside the bound collected an item")
	items := pass(time.Minute)
	require.Len(t, items, 1)
	assert.Equal(t, "update-roll-held:maintenance", items[0].Key)
	assert.Contains(t, items[0].Summary, "held by gc cycle")
	assert.Contains(t, items[0].Summary, "running step archive")
	assert.Len(t, pass(time.Minute), 1, "the item is not collected on every pass while the hold lasts")
	assert.Equal(t, 1, strings.Count(r.logs.String(), "update: a roll has been held "), "the long-hold line is not logged once")
	assert.Contains(t, r.logs.String(), "update: a roll has been held 10m0s by gc cycle (step archive)")
	assert.Empty(t, r.cluster.calls, "a held roll created a Job")
}

// TestUpdateRollHeldClears: a free flag clears the held item, and a hold that
// starts again counts from its own start, not from the first one (gt-b3v1zz).
func TestUpdateRollHeldClears(t *testing.T) {
	t.Parallel()

	r := newUpdateJobRig(t, &config.UpdateConfig{Enabled: true, Window: "03:00"})
	r.pairFor(t, r.commits[2], true, true)
	r.d.maintenanceGCRunning.Store(true)
	r.d.maintenanceFlagHolder.Store("gc cycle")
	collect := func() []attention.Item {
		items, err := (&attentionSources{d: r.d}).collectUpdateRollHeld(context.Background())
		require.NoError(t, err)
		return items
	}

	r.d.triggerUpdate()
	r.clock.Advance(updateMaintenanceBeforeRollBound)
	r.d.triggerUpdate()
	require.Len(t, collect(), 1)

	// A roll check that finds the flag free forgets the hold, and the item with it.
	r.d.maintenanceGCRunning.Store(false)
	r.d.updateRollHold(r.clock.Now(), UpdateFacts{}, "gastown")
	assert.Empty(t, collect(), "the item outlived the flag")

	r.d.maintenanceGCRunning.Store(true)
	r.d.triggerUpdate()
	r.clock.Advance(updateMaintenanceBeforeRollBound - time.Minute)
	r.d.triggerUpdate()
	assert.Empty(t, collect(), "a later hold counted from the first hold's start")
	r.clock.Advance(time.Minute)
	r.d.triggerUpdate()
	assert.Len(t, collect(), 1, "a later hold did not wake the overseer at the bound")
	assert.Equal(t, 2, strings.Count(r.logs.String(), "update: a roll has been held "), "a later hold did not log its own line")
	assert.Empty(t, r.cluster.calls, "a held roll created a Job")
}
