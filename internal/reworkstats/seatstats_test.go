package reworkstats

import (
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/landings"
)

func seatMin(v float64) *float64 { return &v }

func TestSeatStats(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		recs []landings.Record
		want []SeatRow
	}{
		{"rows sorted with rounds and empty agent", []landings.Record{
			{Agent: "zeta", OMRounds: 1, PolecatSecs: 600},
			{Agent: "", OMRounds: 2, PolecatSecs: 1200},
			{Agent: "alpha"},
			{Agent: "alpha", OMRounds: 1, PolecatSecs: 300},
			{Agent: "alpha", OMRounds: 3, PolecatSecs: 900},
			{Agent: "zeta", OMRounds: 1, PolecatSecs: 60},
		}, []SeatRow{
			{Agent: "(none)", Landings: 1, Reviewed: 1, Timed: 1, MedianPolecatMinutes: seatMin(20)},
			{Agent: "alpha", Landings: 3, Reviewed: 2, OneRound: 1, Timed: 2, MedianPolecatMinutes: seatMin(10)},
			{Agent: "zeta", Landings: 2, Reviewed: 2, OneRound: 2, Timed: 2, MedianPolecatMinutes: seatMin(5.5)},
		}},
		{"untimed and bound records take no time", []landings.Record{
			{Agent: "a"},
			{Agent: "a", OMRounds: 1, PolecatSecs: 300, PolecatLowerBound: true},
			{Agent: "a", OMRounds: 1, PolecatSecs: 600, PolecatUpperBound: true},
			{Agent: "a", OMRounds: 1, PolecatSecs: -60},
		}, []SeatRow{{Agent: "a", Landings: 4, Reviewed: 3, OneRound: 3}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := SeatStats(tt.recs); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("SeatStats = %+v, want %+v", got, tt.want)
			}
		})
	}
}
