package daemon

import (
	"testing"

	"github.com/steveyegge/gastown/internal/townhealth"
)

// TestIdleUnderHoldFreeSeats reads only the newest tick. Each row names the
// answer the caller depends on: true means a seat has room, false means the
// pool is full or closed, and an error means no roster can be trusted.
func TestIdleUnderHoldFreeSeats(t *testing.T) {
	t.Parallel()
	oneFree := townhealth.DispatchTick{Seats: []townhealth.DispatchSeat{{Live: 1, Cap: 3}}}
	full := townhealth.DispatchTick{Seats: []townhealth.DispatchSeat{{Live: 3, Cap: 3}, {Live: 2, Cap: 2}}}
	unreadable := townhealth.DispatchTick{RosterUnreadable: true}

	for _, tc := range []struct {
		name    string
		ticks   []townhealth.DispatchTick
		want    bool
		wantErr bool
	}{
		{
			name:  "newest tick has a seat with room",
			ticks: []townhealth.DispatchTick{oneFree},
			want:  true,
		},
		{
			name:  "newest tick has every seat full",
			ticks: []townhealth.DispatchTick{full},
			want:  false,
		},
		{
			name:  "only the newest tick counts",
			ticks: []townhealth.DispatchTick{oneFree, full},
			want:  false,
		},
		{
			name:  "pool closed: a tick with no seats is false",
			ticks: []townhealth.DispatchTick{{}},
			want:  false,
		},
		{
			name:    "no ticks is an error",
			ticks:   nil,
			wantErr: true,
		},
		{
			name:    "newest tick with an unreadable roster is an error",
			ticks:   []townhealth.DispatchTick{oneFree, unreadable},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := idleUnderHoldFreeSeats(tc.ticks)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, want error %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("free seat = %v, want %v", got, tc.want)
			}
		})
	}
}
