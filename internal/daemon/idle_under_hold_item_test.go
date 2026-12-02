package daemon

import (
	"errors"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/stretchr/testify/require"
)

// TestIdleUnderHoldItem pins the item a clean read builds (gt-p2b56q).
func TestIdleUnderHoldItem(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	rec := func(age time.Duration) dispatch.RedHoldRecord {
		return dispatch.RedHoldRecord{Reasons: []dispatch.RedHoldReason{{Kind: "sweep-red", Since: now.Add(-age)}}}
	}
	tests := []struct {
		name        string
		rec         dispatch.RedHoldRecord
		lastLanding time.Time
		freeSeats   bool
		want        *attention.Item
	}{
		{"a hold older than 60 minutes with a free seat and no landing returns one item", rec(90 * time.Minute), time.Time{}, true, &attention.Item{Key: "hold:idle", Kind: attention.KindIdleUnderHold, Severity: attention.SeverityHigh, Summary: "town idle under the red hold: sweep-red 90m. The overseer owns the cure unless the operator reserved it in words."}},
		{"an empty record returns nil", dispatch.RedHoldRecord{}, time.Time{}, true, nil},
		{"a landing 10 minutes ago returns nil", rec(90 * time.Minute), now.Add(-10 * time.Minute), true, nil},
		{"a full roster returns nil", rec(90 * time.Minute), time.Time{}, false, nil},
		{"a reason with no start time returns the item naming it", dispatch.RedHoldRecord{Reasons: []dispatch.RedHoldReason{{Kind: "main-red"}}}, time.Time{}, true, &attention.Item{Key: "hold:idle", Kind: attention.KindIdleUnderHold, Severity: attention.SeverityHigh, Summary: "town idle under the red hold: main-red has no start time, so the hold cannot be judged."}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, _ := idleUnderHoldItem(tt.rec, nil, now, tt.lastLanding, nil, tt.freeSeats, nil)
			require.Equal(t, tt.want, got)
		})
	}
}

// TestIdleUnderHoldItemReadFailsLoud pins that a failed read is never nil (gt-p2b56q).
func TestIdleUnderHoldItemReadFailsLoud(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		holdErr error
		landErr error
		seatErr error
		want    string
	}{
		{"a failed red hold read names the red hold", errors.New("read refused"), nil, nil, "town idle check could not read the red hold: read refused"},
		{"a failed landings read names the landings", nil, errors.New("read refused"), nil, "town idle check could not read the landings: read refused"},
		{"a failed seats read names the seats", nil, nil, errors.New("read refused"), "town idle check could not read the seats: read refused"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, _ := idleUnderHoldItem(dispatch.RedHoldRecord{}, tt.holdErr, time.Time{}, time.Time{}, tt.landErr, true, tt.seatErr)
			require.Equal(t, tt.want, got.Summary)
			require.Equal(t, "hold:idle", got.Key)
		})
	}
}
