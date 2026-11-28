package cmd

import (
	"bytes"
	"testing"

	"github.com/steveyegge/gastown/internal/specdispatch"
)

// TestWriteHeldSeats is gt-1cdpal: a count above its cap prints the seats it
// holds on the line under it, and an above-cap count whose held list is empty
// says the list is unavailable rather than printing nothing, so a reading of
// 9/8 with no entries is not mistaken for no overage. At or under the cap the
// page is unchanged and prints nothing.
func TestWriteHeldSeats(t *testing.T) {
	t.Parallel()
	held := []specdispatch.HeldSeat{
		{Agent: "a", Name: "gastown/alpha", State: specdispatch.SeatStateSession},
		{Agent: "a", Name: "gastown/bravo", State: specdispatch.SeatStateClaim},
	}
	tests := []struct {
		name string
		n    int
		cap  int
		held []specdispatch.HeldSeat
		want string
	}{
		{
			name: "above cap with no held entries says the list is unavailable",
			n:    9,
			cap:  8,
			held: nil,
			want: "  held: list unavailable\n",
		},
		{
			name: "above cap with held entries prints the list",
			n:    3,
			cap:  2,
			held: held,
			want: "  held: gastown/alpha:session, gastown/bravo:claim\n",
		},
		{
			name: "at cap prints nothing",
			n:    2,
			cap:  2,
			held: held,
			want: "",
		},
		{
			name: "under cap prints nothing",
			n:    1,
			cap:  2,
			held: held,
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			writeHeldSeats(&out, tt.n, tt.cap, tt.held)
			if got := out.String(); got != tt.want {
				t.Errorf("writeHeldSeats(%d, %d) wrote %q, want %q", tt.n, tt.cap, got, tt.want)
			}
		})
	}
}
