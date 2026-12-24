package doctor

import (
	"errors"
	"slices"
	"testing"
)

// TestSeatNameRoom: a rig below the pool total is an error naming it with both
// numbers, equal or above is OK, per-seat off is skipped, and a failed seam, a
// pool total of zero or less, or an empty room list is unverified.
func TestSeatNameRoom(t *testing.T) {
	t.Parallel()
	seamErr := errors.New("seam failed")
	mixed := []SeatNameRoom{{Rig: "gastown", Count: 3}, {Rig: "beads", Count: 9}}
	fix := "raise namepool.max_before_numbering and provision the names, or lower the pool total"
	tests := []struct {
		name                 string
		perSeat              bool
		perSeatErr, totalErr error
		total                int
		rooms                []SeatNameRoom
		roomsErr             error
		status               CheckStatus
		message              string
		details              []string
	}{
		{"room below", true, nil, nil, 5, mixed, nil, StatusError, "1 rig(s) have fewer seat names than the pool total of 5", []string{"rig gastown: room 3, pool total 5", fix}},
		{"room equal", true, nil, nil, 5, []SeatNameRoom{{Rig: "gastown", Count: 5}}, nil, StatusOK, "every rig has room for the pool total of 5 seat name(s)", nil},
		{"room above", true, nil, nil, 5, []SeatNameRoom{{Rig: "beads", Count: 9}}, nil, StatusOK, "every rig has room for the pool total of 5 seat name(s)", nil},
		{"per-seat off", false, nil, nil, 5, mixed, nil, StatusSkipped, "no profile has per-seat accounts on, so no rig's seat names were counted", nil},
		{"per-seat unread", true, seamErr, nil, 5, mixed, nil, StatusWarning, "unverified: reading per-seat profiles: seam failed", nil},
		{"pool total unread", true, nil, seamErr, 0, mixed, nil, StatusWarning, "unverified: reading pool total: seam failed", nil},
		{"pool total zero", true, nil, nil, 0, mixed, nil, StatusWarning, "unverified: pool total is 0", nil},
		{"pool total negative", true, nil, nil, -1, mixed, nil, StatusWarning, "unverified: pool total is -1", nil},
		{"rooms unread", true, nil, nil, 5, nil, seamErr, StatusWarning, "unverified: reading rig rooms: seam failed", nil},
		{"no rig read", true, nil, nil, 5, nil, nil, StatusWarning, "unverified: no rig read", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := NewSeatNameRoomCheck(
				func() (bool, error) { return tt.perSeat, tt.perSeatErr },
				func() (int, error) { return tt.total, tt.totalErr },
				func() ([]SeatNameRoom, error) { return tt.rooms, tt.roomsErr },
			).Run(&CheckContext{})
			if got.Status != tt.status || got.Message != tt.message || !slices.Equal(got.Details, tt.details) {
				t.Errorf("got %v %q %q, want %v %q %q", got.Status, got.Message, got.Details, tt.status, tt.message, tt.details)
			}
		})
	}
}
