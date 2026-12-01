package landworker

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/forgejo"
)

// TestPostLandPerCommitLateVerdictFires: with PerCommit set, a late red or green
// for an older commit fires (OnRed, OnGreen); without it the same verdicts move
// nothing (gt-9gxuo7).
func TestPostLandPerCommitLateVerdictFires(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name         string
		older        *forgejo.CombinedStatus
		perCommit    bool
		greens, reds int
	}{
		{"per-commit late red calls OnRed", red(), true, 1, 1},
		{"per-commit late green calls OnGreen", green(), true, 2, 0},
		{"without the field a late red moves nothing", red(), false, 1, 0},
		{"without the field a late green moves nothing", green(), false, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := newOrderedStatus(t, "", redSHA, newerSHA)
			o.run.PerCommit = tc.perCommit
			o.status(newerSHA, green())
			o.status(redSHA, pending(), tc.older)
			o.run.Trigger(ctx, landOf("gt-new", newerSHA))
			o.run.Trigger(ctx, landOf("gt-cul", redSHA))

			o.poll(ctx) // the newer commit is green while the older one is pending
			o.later()
			o.poll(ctx) // the older commit's verdict arrives

			if greens, reds := o.counts(); greens != tc.greens || reds != tc.reds {
				t.Fatalf("green %d red %d, want green %d red %d:\n%s", greens, reds, tc.greens, tc.reds, o.logText())
			}
		})
	}
}

// TestPostLandPerCommitCanceledEntrySurvivesANewerGreen: a newer green covers a
// canceled entry for an older commit unless PerCommit is set. With it the entry
// stays, and Alarms reports it once its timeout passes (gt-9gxuo7).
func TestPostLandPerCommitCanceledEntrySurvivesANewerGreen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		perCommit bool
		raised    bool
	}{
		{"per-commit keeps the canceled entry", true, true},
		{"without the field the newer green covers it", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := newOrderedStatus(t, "", redSHA, newerSHA)
			o.run.PerCommit = tc.perCommit
			o.status(redSHA, canceledRun)
			o.status(newerSHA, green())
			o.run.Trigger(ctx, landOf("gt-cul", redSHA))
			o.run.Trigger(ctx, landOf("gt-new", newerSHA))

			o.poll(ctx) // the canceled read, then the newer green in the same pass
			o.clk.Advance(time.Hour)
			alarms, err := o.run.Alarms(o.clk.Now())
			raised := slices.ContainsFunc(alarms.Unknown, func(u PostLandUnknown) bool { return u.SHA == redSHA })
			if err != nil || raised != tc.raised {
				t.Fatalf("raised %v (%v), want %v:\n%s", raised, err, tc.raised, o.logText())
			}
		})
	}
}
