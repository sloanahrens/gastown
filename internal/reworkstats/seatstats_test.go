package reworkstats

import (
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/land"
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
			if got := SeatStats(tt.recs, nil); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("SeatStats = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestSeatStatsVerdicts: verdicts and rejections count per review Agent, a flagged
// approval is rejected, a no-agent review counts for no one and a verdict-only seat keeps a row.
func TestSeatStatsVerdicts(t *testing.T) {
	t.Parallel()
	got := SeatStats([]landings.Record{{Agent: "sbx-flash"}}, []land.ReviewRecord{
		{Agent: "sbx-flash", Verdict: land.VerdictApprove},
		{Agent: "sbx-flash", Verdict: land.VerdictRequestChanges},
		{Agent: "sbx-flash", Verdict: land.VerdictApprove, Rejected: true},
		{Agent: "sbx-haiku", Verdict: land.VerdictApprove},
		{Agent: "", Verdict: land.VerdictRequestChanges},
	})
	want := []SeatRow{{Agent: "sbx-flash", Landings: 1, Verdicts: 3, Rejected: 2}, {Agent: "sbx-haiku", Verdicts: 1}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("SeatStats = %+v, want %+v", got, want)
	}
}
