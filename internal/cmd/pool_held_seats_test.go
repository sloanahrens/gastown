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
// page is unchanged and prints nothing. Each line carries the scope it was
// given, key, so a seat's list and the total's are told apart (gt-e6i442).
func TestWriteHeldSeats(t *testing.T) {
	t.Parallel()
	held := []specdispatch.HeldSeat{
		{Agent: "a", Name: "gastown/alpha", State: specdispatch.SeatStateSession},
		{Agent: "a", Name: "gastown/bravo", State: specdispatch.SeatStateClaim},
	}
	tests := []struct {
		name string
		key  string
		n    int
		cap  int
		held []specdispatch.HeldSeat
		want string
	}{
		{
			name: "above cap with no held entries says the list is unavailable",
			key:  "deepseek-flash",
			n:    9,
			cap:  8,
			held: nil,
			want: "  held (deepseek-flash): list unavailable\n",
		},
		{
			name: "above cap with held entries prints the list",
			key:  "total",
			n:    3,
			cap:  2,
			held: held,
			want: "  held (total): gastown/alpha:session, gastown/bravo:claim\n",
		},
		{
			name: "at cap prints nothing",
			key:  "a",
			n:    2,
			cap:  2,
			held: held,
			want: "",
		},
		{
			name: "under cap prints nothing",
			key:  "a",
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
			writeHeldSeats(&out, tt.key, tt.n, tt.cap, tt.held)
			if got := out.String(); got != tt.want {
				t.Errorf("writeHeldSeats(%q, %d, %d) wrote %q, want %q", tt.key, tt.n, tt.cap, got, tt.want)
			}
		})
	}
}
