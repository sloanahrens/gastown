package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/townhealth"
)

// idleUnderHoldNowAt is the clock the collector tests read at.
var idleUnderHoldNowAt = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

// idleUnderHoldSources is a collector over a town with no landing rigs, so the
// only reads are the red hold and the recorded ticks.
func idleUnderHoldSources(d *Daemon) *attentionSources {
	return &attentionSources{d: d, now: idleUnderHoldNowAt, landingRigs: func() []string { return nil }}
}

// idleUnderHoldHold writes a hold whose one reason started 90 minutes ago.
func idleUnderHoldHold(t *testing.T, d *Daemon) {
	t.Helper()
	require.NoError(t, dispatch.WriteRedHold(d.config.TownRoot, dispatch.RedHoldRecord{
		Reasons: []dispatch.RedHoldReason{{Kind: dispatch.RedHoldSweepRed, Since: idleUnderHoldNowAt.Add(-90 * time.Minute)}},
	}))
}

// idleUnderHoldFreeTick is one recorded tick with a seat that has room.
func idleUnderHoldFreeTick() []recordedDispatchTick {
	return []recordedDispatchTick{{DispatchTick: townhealth.DispatchTick{
		Seats: []townhealth.DispatchSeat{{Live: 1, Cap: 3}},
	}}}
}

// TestCollectIdleUnderHoldRaises pins that a 90 minute hold with a free seat in
// the newest tick and no landing raises one hold:idle item (gt-0ew5aa).
func TestCollectIdleUnderHoldRaises(t *testing.T) {
	t.Parallel()
	d := &Daemon{config: DefaultConfig(t.TempDir())}
	idleUnderHoldHold(t, d)
	d.dispatchTicks = idleUnderHoldFreeTick()

	items, err := idleUnderHoldSources(d).collectIdleUnderHold(context.Background())
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, "hold:idle", items[0].Key)
	require.Equal(t, attention.KindIdleUnderHold, items[0].Kind)
}

// TestCollectIdleUnderHoldReadFailsLoud pins that a failed read raises the item
// naming that read, never nothing (gt-0ew5aa), one row per failed read.
func TestCollectIdleUnderHoldReadFailsLoud(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		setup   func(t *testing.T, d *Daemon)
		wantSay string
	}{
		{"an unreadable red hold file names the red hold", func(t *testing.T, d *Daemon) {
			path := dispatch.RedHoldPath(d.config.TownRoot)
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			require.NoError(t, os.WriteFile(path, []byte("{not json"), 0o600))
			d.dispatchTicks = idleUnderHoldFreeTick()
		}, "could not read the red hold"},
		{"a town with no recorded tick names the seats", func(t *testing.T, d *Daemon) {
			idleUnderHoldHold(t, d)
		}, "could not read the seats"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{config: DefaultConfig(t.TempDir())}
			tc.setup(t, d)

			items, err := idleUnderHoldSources(d).collectIdleUnderHold(context.Background())
			require.NoError(t, err)
			require.Len(t, items, 1, "a failed read raises one item")
			require.Equal(t, "hold:idle", items[0].Key)
			require.Contains(t, items[0].Summary, tc.wantSay)
		})
	}
}
