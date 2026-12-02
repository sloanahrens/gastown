package daemon

import (
	"context"
	"errors"
	"io"
	"log"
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

// idleUnderHoldTestDaemon is a daemon with a recording notifier and a free
// newest tick, so a hold past the raise bound raises and one past the escalate
// bound escalates.
func idleUnderHoldTestDaemon(t *testing.T) (*Daemon, *notifyfake.Recorder) {
	t.Helper()
	d := &Daemon{config: DefaultConfig(t.TempDir()), logger: log.New(io.Discard, "", 0)}
	rec := notifyfake.New()
	d.notifier = rec
	d.dispatchTicks = idleUnderHoldFreeTick()
	return d, rec
}

// TestIdleUnderHoldEscalationFailureRetriesNextTick pins that a failed
// escalation send is retried on the next tick, once, and the tick that then
// succeeds is not repeated (gt-q79tvo).
func TestIdleUnderHoldEscalationFailureRetriesNextTick(t *testing.T) {
	t.Parallel()
	d, rec := idleUnderHoldTestDaemon(t)
	idleUnderHoldHoldSince(t, d, idleUnderHoldNowAt.Add(-idleUnderHoldEscalateAfter))

	refused := errors.New("notifier refused")
	rec.Fail(notifyfake.KindEscalate, refused)
	items, err := idleUnderHoldSources(d).collectIdleUnderHold(context.Background())
	require.NoError(t, err)
	require.Len(t, items, 1, "a failed send still raises the item")
	require.Len(t, rec.Escalations(), 1)
	require.ErrorIs(t, rec.Escalations()[0].Err, refused)

	rec.Fail(notifyfake.KindEscalate, nil)
	_, err = idleUnderHoldSources(d).collectIdleUnderHold(context.Background())
	require.NoError(t, err)
	require.Len(t, rec.Escalations(), 2, "the next tick sends again")
	require.NoError(t, rec.Escalations()[1].Err)

	_, err = idleUnderHoldSources(d).collectIdleUnderHold(context.Background())
	require.NoError(t, err)
	require.Len(t, rec.Escalations(), 2, "and only once")
}

// TestIdleUnderHoldEscalationFailureIsLoud pins that the tick whose send failed
// says so on its item (gt-q79tvo): the Summary names the undelivered escalation
// and the error, while the tick that delivers carries the plain Summary.
func TestIdleUnderHoldEscalationFailureIsLoud(t *testing.T) {
	t.Parallel()
	d, rec := idleUnderHoldTestDaemon(t)
	idleUnderHoldHoldSince(t, d, idleUnderHoldNowAt.Add(-idleUnderHoldEscalateAfter))

	refused := errors.New("notifier refused")
	rec.Fail(notifyfake.KindEscalate, refused)
	items, err := idleUnderHoldSources(d).collectIdleUnderHold(context.Background())
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Contains(t, items[0].Summary, "escalation not delivered: "+refused.Error())

	rec.Fail(notifyfake.KindEscalate, nil)
	items, err = idleUnderHoldSources(d).collectIdleUnderHold(context.Background())
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.NotContains(t, items[0].Summary, "escalation not delivered", "a delivered tick does not carry the failure")
}

// TestIdleUnderHoldFailureNoHoldNothingToRetry pins that a town with no red
// hold sends nothing and records nothing, so no retry is pending (gt-q79tvo):
// two quiet ticks with a failing notifier configured attempt no send, and the
// first hold still escalates once.
func TestIdleUnderHoldFailureNoHoldNothingToRetry(t *testing.T) {
	t.Parallel()
	d, rec := idleUnderHoldTestDaemon(t)
	rec.Fail(notifyfake.KindEscalate, errors.New("notifier refused"))

	for i := 0; i < 2; i++ {
		items, err := idleUnderHoldSources(d).collectIdleUnderHold(context.Background())
		require.NoError(t, err)
		require.Empty(t, items, "no hold raises no item")
	}
	require.Empty(t, rec.Escalations(), "no hold attempts no escalation")

	rec.Fail(notifyfake.KindEscalate, nil)
	idleUnderHoldHoldSince(t, d, idleUnderHoldNowAt.Add(-idleUnderHoldEscalateAfter))
	_, err := idleUnderHoldSources(d).collectIdleUnderHold(context.Background())
	require.NoError(t, err)
	require.Len(t, rec.Escalations(), 1, "the first hold still sends, so the quiet ticks recorded nothing")
}

// TestIdleUnderHoldEscalationState pins the escalation record across ticks
// (gt-mgaetw): the oldest reason clearing while a younger one remains escalates
// once more, and a hold that starts after an earlier one lifts escalates again.
func TestIdleUnderHoldEscalationState(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, d *Daemon, rec *notifyfake.Recorder)
	}{
		{"the oldest reason clearing escalates once more", func(t *testing.T, d *Daemon, rec *notifyfake.Recorder) {
			oldest := idleUnderHoldNowAt.Add(-130 * time.Minute)
			younger := idleUnderHoldNowAt.Add(-125 * time.Minute)
			require.NoError(t, dispatch.WriteRedHold(d.config.TownRoot, dispatch.RedHoldRecord{Reasons: []dispatch.RedHoldReason{
				{Kind: dispatch.RedHoldSweepRed, Since: oldest},
				{Kind: dispatch.RedHoldMainRed, Since: younger},
			}}))
			_, err := idleUnderHoldSources(d).collectIdleUnderHold(context.Background())
			require.NoError(t, err)
			require.Len(t, rec.Escalations(), 1)
			require.Equal(t, "idle-under-hold:"+oldest.UTC().Format(time.RFC3339), rec.Escalations()[0].Escalation.Fingerprint)

			require.NoError(t, dispatch.WriteRedHold(d.config.TownRoot, dispatch.RedHoldRecord{Reasons: []dispatch.RedHoldReason{
				{Kind: dispatch.RedHoldMainRed, Since: younger},
			}}))
			_, err = idleUnderHoldSources(d).collectIdleUnderHold(context.Background())
			require.NoError(t, err)
			require.Len(t, rec.Escalations(), 2, "the oldest reason clearing escalates once more under the younger start")
			require.Equal(t, "idle-under-hold:"+younger.UTC().Format(time.RFC3339), rec.Escalations()[1].Escalation.Fingerprint)

			_, err = idleUnderHoldSources(d).collectIdleUnderHold(context.Background())
			require.NoError(t, err)
			require.Len(t, rec.Escalations(), 2, "the tick after the younger start is recorded sends nothing more")
		}},
		{"a hold after the earlier one lifts escalates", func(t *testing.T, d *Daemon, rec *notifyfake.Recorder) {
			idleUnderHoldHoldSince(t, d, idleUnderHoldNowAt.Add(-125*time.Minute))
			_, err := idleUnderHoldSources(d).collectIdleUnderHold(context.Background())
			require.NoError(t, err)
			require.Len(t, rec.Escalations(), 1)

			require.NoError(t, dispatch.WriteRedHold(d.config.TownRoot, dispatch.RedHoldRecord{}))
			_, err = idleUnderHoldSources(d).collectIdleUnderHold(context.Background())
			require.NoError(t, err)

			idleUnderHoldHoldSince(t, d, idleUnderHoldNowAt.Add(-idleUnderHoldEscalateAfter))
			_, err = idleUnderHoldSources(d).collectIdleUnderHold(context.Background())
			require.NoError(t, err)
			require.Len(t, rec.Escalations(), 2, "a hold that starts after the earlier one lifts escalates again")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, rec := idleUnderHoldTestDaemon(t)
			tc.run(t, d, rec)
		})
	}
}

// TestIdleUnderHoldNoHoldSendsNothing pins that a town with no red hold sends
// no escalation (gt-mgaetw).
func TestIdleUnderHoldNoHoldSendsNothing(t *testing.T) {
	t.Parallel()
	d := &Daemon{config: DefaultConfig(t.TempDir())}
	rec := notifyfake.New()
	d.notifier = rec

	items, err := idleUnderHoldSources(d).collectIdleUnderHold(context.Background())
	require.NoError(t, err)
	require.Empty(t, items)
	require.Empty(t, rec.Escalations())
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
