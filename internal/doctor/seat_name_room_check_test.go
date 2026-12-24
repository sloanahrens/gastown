package doctor

import (
	"errors"
	"strings"
	"testing"
)

// TestSeatNameRoom: a rig below the pool total is an error naming it with both
// numbers, equal or above is OK, per-seat off is skipped, a failed seam is unverified.
func TestSeatNameRoom(t *testing.T) {
	t.Parallel()
	seamErr := errors.New("seam failed")
	mixed := []seatNameRoom{{Rig: "gastown", Count: 3}, {Rig: "beads", Count: 9}}
	tests := []struct {
		name       string
		perSeat    bool
		perSeatErr error
		total      int
		totalErr   error
		rooms      []seatNameRoom
		roomsErr   error
		status     CheckStatus
		want       []string
	}{
		{"room below", true, nil, 5, nil, mixed, nil, StatusError, []string{"gastown", "room 3", "pool total 5", "namepool.max_before_numbering", "lower the pool total"}},
		{"room equal", true, nil, 5, nil, []seatNameRoom{{Rig: "gastown", Count: 5}}, nil, StatusOK, []string{"every rig"}},
		{"room above", true, nil, 5, nil, []seatNameRoom{{Rig: "beads", Count: 9}}, nil, StatusOK, []string{"every rig"}},
		{"per-seat off", false, nil, 5, nil, mixed, nil, StatusSkipped, []string{"per-seat"}},
		{"per-seat unread", true, seamErr, 5, nil, mixed, nil, StatusWarning, []string{"unverified", seamErr.Error()}},
		{"pool total unread", true, nil, 0, seamErr, mixed, nil, StatusWarning, []string{"unverified", seamErr.Error()}},
		{"rooms unread", true, nil, 5, nil, nil, seamErr, StatusWarning, []string{"unverified", seamErr.Error()}},
		{"negative pool total", true, nil, -1, nil, mixed, nil, StatusWarning, []string{"unverified", "negative"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := NewSeatNameRoomCheck(
				func() (bool, error) { return tt.perSeat, tt.perSeatErr },
				func() (int, error) { return tt.total, tt.totalErr },
				func() ([]seatNameRoom, error) { return tt.rooms, tt.roomsErr },
			).Run(&CheckContext{})
			if got.Status != tt.status {
				t.Fatalf("status = %v, want %v", got.Status, tt.status)
			}
			text := strings.Join(append([]string{got.Message}, got.Details...), "; ")
			for _, want := range tt.want {
				if !strings.Contains(text, want) {
					t.Errorf("%q lacks %q", text, want)
				}
			}
		})
	}
}
