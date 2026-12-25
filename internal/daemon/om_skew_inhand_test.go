package daemon

import (
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"testing"
)

// TestOMSkewInHand: a skew past the planner's thresholds that a landed om pin
// or an open refresh bead covers gives no escalation, clears om-skew saying it
// is in hand, and logs the pin or bead (gt-m8u2io).
func TestOMSkewInHand(t *testing.T) {
	t.Parallel()
	commits := imagePinsFileBehind
	for _, tc := range []struct {
		name   string
		inHand func(*Daemon, string)
		want   string
	}{
		{"a landed om pin waiting for a roll", func(d *Daemon, checkout string) {
			writeOMPins(t, checkout, omSkewRemoteSHA)
			d.imagePinsEnsureFn = func(context.Context, string, string, string) (string, error) {
				return checkout, nil
			}
		}, omSkewRemoteSHA[:8]},
		{"an open refresh bead", func(d *Daemon, _ string) {
			d.imagePinsBeadRunner = func(context.Context, string, []string, []string) ([]byte, []byte, error) {
				return []byte(`[{"id":"gt-r2","status":"open","created_at":"2026-12-25T10:00:00Z"}]`), nil, nil
			}
		}, "gt-r2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, rec := omSkewLaggingDaemon(t, &commits)
			var logs lockedBuffer
			d.logger = log.New(&logs, "", 0)
			tc.inHand(d, t.TempDir())

			// Twice, as two hourly checks: the line is logged once per change.
			d.omSkewOnce()
			d.omSkewOnce()

			if esc := rec.Escalations(); len(esc) != 0 {
				t.Errorf("escalations = %+v, want none with a skew in hand", esc)
			}
			clears := rec.Clears()
			if len(clears) != 1 || !slices.Contains(clears[0].Fingerprints, omSkewAlertKey) || !strings.Contains(clears[0].Reason, "in hand") {
				t.Errorf("clears = %+v, want one under %s saying the skew is in hand", clears, omSkewAlertKey)
			}
			if n := strings.Count(logs.String(), tc.want); n != 1 {
				t.Errorf("log = %q, want the in-hand line naming %q once across two checks", logs.String(), tc.want)
			}
		})
	}
}

// TestOMSkewUnreadableInHandReadLeavesTheAlert: an unreadable pins file and a
// failed refresh-bead list give no escalation and no clear (gt-m8u2io).
func TestOMSkewUnreadableInHandReadLeavesTheAlert(t *testing.T) {
	t.Parallel()
	commits := imagePinsFileBehind
	for _, tc := range []struct {
		name  string
		spoil func(*Daemon, string)
	}{
		{"an unreadable pin file", func(d *Daemon, empty string) {
			d.imagePinsEnsureFn = func(context.Context, string, string, string) (string, error) {
				return empty, nil
			}
		}},
		{"a failed bead list", func(d *Daemon, _ string) {
			d.imagePinsBeadRunner = func(context.Context, string, []string, []string) ([]byte, []byte, error) {
				return nil, nil, errors.New("bd unreachable")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, rec := omSkewLaggingDaemon(t, &commits)
			var logs lockedBuffer
			d.logger = log.New(&logs, "", 0)
			tc.spoil(d, t.TempDir())

			d.omSkewOnce()

			if esc, clr := rec.Escalations(), rec.Clears(); len(esc) != 0 || len(clr) != 0 {
				t.Errorf("escalations = %+v, clears = %+v, want neither", esc, clr)
			}
			if !strings.Contains(logs.String(), "leaving the alert state as it is") {
				t.Errorf("log = %q, want the error leaving the alert state", logs.String())
			}
		})
	}
}
