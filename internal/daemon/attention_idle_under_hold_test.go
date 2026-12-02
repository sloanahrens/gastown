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
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
	"github.com/steveyegge/gastown/internal/townhealth"
)

// idleUnderHoldUnreadableLandings leaves rig's landings file with a line the
// reader cannot parse, so reading the landings fails naming that rig.
func idleUnderHoldUnreadableLandings(t *testing.T, town, rig string) {
	t.Helper()
	f := appendIdleUnderHoldLanding(t, town, rig, idleUnderHoldNowAt.Add(-5*time.Minute))
	require.NoError(t, os.WriteFile(f.Path, []byte("{not json\n"), 0o600))
}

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

// idleUnderHoldHoldSince writes a hold whose one reason started at since.
func idleUnderHoldHoldSince(t *testing.T, d *Daemon, since time.Time) {
	t.Helper()
	require.NoError(t, dispatch.WriteRedHold(d.config.TownRoot, dispatch.RedHoldRecord{
		Reasons: []dispatch.RedHoldReason{{Kind: dispatch.RedHoldSweepRed, Since: since}},
	}))
}

// TestIdleUnderHoldEscalatesOnceAt120 pins the escalation bound and the
// once-per-hold record (gt-mgaetw): a hold 119 minutes old sends nothing, one
// 120 minutes old sends one escalation carrying the item's Summary under the
// oldest reason's start, and the tick after sends nothing more.
func TestIdleUnderHoldEscalatesOnceAt120(t *testing.T) {
	t.Parallel()
	d := &Daemon{config: DefaultConfig(t.TempDir())}
	rec := notifyfake.New()
	d.notifier = rec
	d.dispatchTicks = idleUnderHoldFreeTick()

	idleUnderHoldHoldSince(t, d, idleUnderHoldNowAt.Add(-119*time.Minute))
	_, err := idleUnderHoldSources(d).collectIdleUnderHold(context.Background())
	require.NoError(t, err)
	require.Empty(t, rec.Escalations(), "a hold 119 minutes old sends nothing")

	start := idleUnderHoldNowAt.Add(-idleUnderHoldEscalateAfter)
	idleUnderHoldHoldSince(t, d, start)
	items, err := idleUnderHoldSources(d).collectIdleUnderHold(context.Background())
	require.NoError(t, err)
	require.Len(t, items, 1)
	escalations := rec.Escalations()
	require.Len(t, escalations, 1, "a hold 120 minutes old sends one escalation")
	require.Equal(t, items[0].Summary, escalations[0].Escalation.Reason, "the escalation carries the Summary")
	require.Equal(t, "idle-under-hold:"+start.UTC().Format(time.RFC3339), escalations[0].Escalation.Fingerprint)

	_, err = idleUnderHoldSources(d).collectIdleUnderHold(context.Background())
	require.NoError(t, err)
	require.Len(t, rec.Escalations(), 1, "the next tick sends nothing more")
}

// TestIdleUnderHoldNoHoldSendsNothing pins that a town with no red hold sends
// no escalation and records no sent key (gt-mgaetw).
func TestIdleUnderHoldNoHoldSendsNothing(t *testing.T) {
	t.Parallel()
	d := &Daemon{config: DefaultConfig(t.TempDir())}
	rec := notifyfake.New()
	d.notifier = rec

	items, err := idleUnderHoldSources(d).collectIdleUnderHold(context.Background())
	require.NoError(t, err)
	require.Empty(t, items)
	require.Empty(t, rec.Escalations())
	require.Empty(t, d.idleUnderHoldEscalated, "a town with no hold records no sent key")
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

// TestCollectIdleUnderHoldReadsOnlyWhenHeld pins what the collector reads
// around the hold (gt-0ew5aa): a town with no red hold raises no item and reads
// neither the landings nor the ticks, so an unreadable landings file cannot
// raise one; a held reason with an unreadable landings file raises the item
// naming the landing read.
func TestCollectIdleUnderHoldReadsOnlyWhenHeld(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		setup   func(t *testing.T, d *Daemon)
		wantSay string
	}{
		{"no hold reads no landings and no ticks", func(t *testing.T, d *Daemon) {
			idleUnderHoldUnreadableLandings(t, d.config.TownRoot, "alpha")
		}, ""},
		{"a held reason names the failed landing read", func(t *testing.T, d *Daemon) {
			idleUnderHoldHold(t, d)
			idleUnderHoldUnreadableLandings(t, d.config.TownRoot, "alpha")
			d.dispatchTicks = idleUnderHoldFreeTick()
		}, "could not read the landings"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{config: DefaultConfig(t.TempDir())}
			tc.setup(t, d)
			src := idleUnderHoldSources(d)
			src.landingRigs = func() []string { return []string{"alpha"} }

			items, err := src.collectIdleUnderHold(context.Background())
			require.NoError(t, err)
			if tc.wantSay == "" {
				require.Empty(t, items, "a town with no hold raises nothing")
				return
			}
			require.Len(t, items, 1)
			require.Equal(t, "hold:idle", items[0].Key)
			require.Contains(t, items[0].Summary, tc.wantSay)
		})
	}
}
