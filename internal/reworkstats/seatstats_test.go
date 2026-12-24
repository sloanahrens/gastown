package reworkstats

import (
	"encoding/json"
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
		rejs []land.RejectionRecord
		want []SeatRow
	}{
		{"rows sorted with rounds and empty agent", []landings.Record{
			{Agent: "zeta", OMRounds: 1, PolecatSecs: 600},
			{Agent: "", OMRounds: 2, PolecatSecs: 1200},
			{Agent: "alpha"},
			{Agent: "alpha", OMRounds: 1, PolecatSecs: 300},
			{Agent: "alpha", OMRounds: 3, PolecatSecs: 900},
			{Agent: "zeta", OMRounds: 1, PolecatSecs: 60},
		}, nil, []SeatRow{
			{Agent: "(none)", Landings: 1, Reviewed: 1, Timed: 1, MedianPolecatMinutes: seatMin(20)},
			{Agent: "alpha", Landings: 3, Reviewed: 2, OneRound: 1, Timed: 2, MedianPolecatMinutes: seatMin(10)},
			{Agent: "zeta", Landings: 2, Reviewed: 2, OneRound: 2, Timed: 2, MedianPolecatMinutes: seatMin(5.5)},
		}},
		{"untimed and bound records take no time", []landings.Record{
			{Agent: "a"},
			{Agent: "a", OMRounds: 1, PolecatSecs: 300, PolecatLowerBound: true},
			{Agent: "a", OMRounds: 1, PolecatSecs: 600, PolecatUpperBound: true},
			{Agent: "a", OMRounds: 1, PolecatSecs: -60},
		}, nil, []SeatRow{{Agent: "a", Landings: 4, Reviewed: 3, OneRound: 3}}},
		{"gate and conflict rejections count distinct per rig bead kind head", nil, []land.RejectionRecord{
			{Rig: "gastown", BeadID: "gt-a", Kind: "gate", Agent: "sbx-flash", Head: "h1"},
			{Rig: "gastown", BeadID: "gt-a", Kind: "gate", Agent: "sbx-flash", Head: "h1"},
			{Rig: "gastown", BeadID: "gt-a", Kind: "conflict", Agent: "sbx-flash", Head: "h1"},
			{Rig: "gastown", BeadID: "gt-a", Kind: "gate", Agent: "sbx-flash", Head: "h2"},
			{Rig: "om", BeadID: "gt-a", Kind: "gate", Agent: "sbx-flash", Head: "h1"},
			{Rig: "gastown", BeadID: "gt-b", Kind: "gate", Agent: "sbx-flash", Head: "h1"},
			{Rig: "gastown", BeadID: "gt-c", Kind: "gate", Agent: "sbx-haiku", Head: "h3"},
			{Rig: "gastown", BeadID: "gt-c", Kind: "conflict", Agent: "sbx-haiku", Head: "h4"},
		}, []SeatRow{
			{Agent: "sbx-flash", GateRejected: 4, ConflictRejected: 1},
			{Agent: "sbx-haiku", GateRejected: 1, ConflictRejected: 1},
		}},
		{"other kinds and empty agents are not counted", nil, []land.RejectionRecord{
			{Rig: "gastown", BeadID: "gt-a", Kind: "review", Agent: "sbx-flash", Head: "h1"},
			{Rig: "gastown", BeadID: "gt-b", Kind: "gate", Agent: "", Head: "h2"},
		}, []SeatRow{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := SeatStats(tt.recs, nil, tt.rejs); !reflect.DeepEqual(got, tt.want) {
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
	}, nil)
	want := []SeatRow{{Agent: "sbx-flash", Landings: 1, Verdicts: 3, Rejected: 2}, {Agent: "sbx-haiku", Verdicts: 1}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("SeatStats = %+v, want %+v", got, want)
	}
}

// TestSeatRowJSONHasRejectionFields: the seat report's JSON carries
// gate_rejected and conflict_rejected with their counts, a zero included, so
// the ledger's count is the field's value.
func TestSeatRowJSONHasRejectionFields(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(SeatRow{Agent: "sbx-flash", GateRejected: 2, ConflictRejected: 0})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]float64{"gate_rejected": 2, "conflict_rejected": 0} {
		if f, ok := got[key].(float64); !ok || f != want {
			t.Errorf("SeatRow JSON = %s, want %q = %v", raw, key, want)
		}
	}
}
