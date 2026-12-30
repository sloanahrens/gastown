package landworker

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/forgejo"
)

// skippedRun is a superseded commit's check the workflow skipped.
var skippedRun = combinedFor(statusContext, forgejo.StateSkipped)

// TestPostLandPerCommitSkippedEntryCoveredByNewerGreen: a per-commit runner
// drops a skipped older entry when a newer commit it is an ancestor of reads
// success in the same pass; other entries and unproven ancestry wait (gt-ziilat).
func TestPostLandPerCommitSkippedEntryCoveredByNewerGreen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		entry   *forgejo.CombinedStatus
		setup   func(o *orderedStatus)
		later   bool
		pending []string
		log     string
	}{
		{"a skipped ancestor is dropped", skippedRun, nil, false, nil, "dropping the pending verdict for " + short(redSHA) + " (landed by gt-sup): its check was skipped and the newer commit " + short(newerSHA) + " passed"},
		{"IsAncestor false keeps it", skippedRun, func(o *orderedStatus) { o.order = []string{greenSHA, newerSHA, redSHA} }, false, []string{redSHA}, ""},
		{"an ancestry error keeps it", skippedRun, func(o *orderedStatus) { o.ancErr = errors.New("git: bad object") }, false, []string{redSHA}, "covering " + short(redSHA)},
		{"no ancestry reader keeps it", skippedRun, func(o *orderedStatus) { o.run.IsAncestor = nil }, false, []string{redSHA}, ""},
		{"a pass with no green keeps it", skippedRun, nil, true, []string{redSHA}, ""},
		{"a canceled ancestor stays under a green", canceledRun, nil, false, []string{redSHA}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := newOrderedStatus(t, "", redSHA, newerSHA)
			o.run.PerCommit = true
			if tc.setup != nil {
				tc.setup(o)
			}
			o.status(redSHA, tc.entry)
			o.status(newerSHA, green())
			o.run.Trigger(ctx, landOf("gt-new", newerSHA))
			if !tc.later {
				o.run.Trigger(ctx, landOf("gt-sup", redSHA))
			}
			o.poll(ctx)
			if tc.later {
				o.run.Trigger(ctx, landOf("gt-sup", redSHA))
				o.later()
				o.poll(ctx)
			}
			st, err := o.run.State.Load()
			if err != nil {
				t.Fatalf("loading the state: %v", err)
			}
			var got []string
			for _, e := range st.PostLandPending {
				got = append(got, e.Land.Commit)
			}
			if !slices.Equal(got, tc.pending) {
				t.Fatalf("pending = %v, want %v:\n%s", got, tc.pending, o.logText())
			}
			log := o.logText()
			if !strings.Contains(log, tc.log) || (tc.log == "" && strings.Contains(log, "covering ")) {
				t.Fatalf("log lacks %q:\n%s", tc.log, log)
			}
		})
	}
}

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
