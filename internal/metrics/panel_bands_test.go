package metrics

import (
	"testing"
	"time"
)

// bandNow is the fixed clock the band rows are measured against, the day the
// bead's live figures were taken.
var bandNow = time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)

// bandRow is a landing row holding the cells estimateBandOf reads.
func bandRow(minutes, landedAt, rejected, overrun string) Row {
	return Row{
		"sp_minutes":              minutes,
		"landed_at":               landedAt,
		"rejected_before_landing": rejected,
		"reached_overrun_stop":    overrun,
	}
}

// bandAt is a landed_at offset from bandNow, so a window case is stated in
// whole hours.
func bandAt(offset time.Duration) string {
	return bandNow.Add(offset).UTC().Format(time.RFC3339)
}

func TestEstimateBandOf(t *testing.T) {
	t.Parallel()
	t.Run("the five bands are named narrowest first", func(t *testing.T) {
		want := []string{"6 min or under", "6 to 8", "8 to 10", "10 to 12", "over 12"}
		if len(estimateBandNames) != len(want) {
			t.Fatalf("estimateBandNames has %d names, want %d", len(estimateBandNames), len(want))
		}
		for i, name := range want {
			if estimateBandNames[i] != name {
				t.Errorf("estimateBandNames[%d] = %q, want %q", i, estimateBandNames[i], name)
			}
		}
	})

	tests := []struct {
		name         string
		row          Row
		wantBand     int
		wantRejected bool
		wantOverrun  bool
		wantOK       bool
	}{
		{
			name:     "6 is the top of the first band",
			row:      bandRow("6", bandAt(-48*time.Hour), "0", "0"),
			wantBand: 0, wantOK: true,
		},
		{
			name:     "a value just over 6 is the second band",
			row:      bandRow("6.1", bandAt(-48*time.Hour), "0", "0"),
			wantBand: 1, wantOK: true,
		},
		{
			name:     "8 is the top of the second band",
			row:      bandRow("8", bandAt(-48*time.Hour), "0", "0"),
			wantBand: 1, wantOK: true,
		},
		{
			name:     "10 is the top of the third band",
			row:      bandRow("10", bandAt(-48*time.Hour), "0", "0"),
			wantBand: 2, wantOK: true,
		},
		{
			name:     "12 is the top of the fourth band",
			row:      bandRow("12", bandAt(-48*time.Hour), "0", "0"),
			wantBand: 3, wantOK: true,
		},
		{
			name:     "above 12 is the last band",
			row:      bandRow("12.1", bandAt(-48*time.Hour), "0", "0"),
			wantBand: 4, wantOK: true,
		},
		{
			name:     "a value between zero and 6 is the first band",
			row:      bandRow("0.5", bandAt(-48*time.Hour), "0", "0"),
			wantBand: 0, wantOK: true,
		},
		{name: "a blank sp_minutes is skipped", row: bandRow("", bandAt(-48*time.Hour), "0", "0")},
		{name: "a zero sp_minutes is skipped", row: bandRow("0", bandAt(-48*time.Hour), "0", "0")},
		{name: "a negative sp_minutes is skipped", row: bandRow("-3", bandAt(-48*time.Hour), "0", "0")},
		{name: "a non-numeric sp_minutes is skipped", row: bandRow("fast", bandAt(-48*time.Hour), "0", "0")},
		{name: "a blank landed_at is skipped", row: bandRow("7", "", "0", "0")},
		{name: "an unparsable landed_at is skipped", row: bandRow("7", "yesterday", "0", "0")},
		{
			name:     "27 days old is inside the window",
			row:      bandRow("7", bandAt(-27*24*time.Hour), "0", "0"),
			wantBand: 1, wantOK: true,
		},
		{
			name:     "28 days old is inside the window",
			row:      bandRow("7", bandAt(-28*24*time.Hour), "0", "0"),
			wantBand: 1, wantOK: true,
		},
		{name: "29 days old is outside the window", row: bandRow("7", bandAt(-29*24*time.Hour), "0", "0")},
		{
			name:     "a landing at now is inside the window",
			row:      bandRow("7", bandAt(0), "0", "0"),
			wantBand: 1, wantOK: true,
		},
		{name: "a future landing is skipped", row: bandRow("7", bandAt(time.Hour), "0", "0")},
		{
			name:     "a rejected cell of 1 flags rejected",
			row:      bandRow("7", bandAt(-48*time.Hour), "1", "0"),
			wantBand: 1, wantRejected: true, wantOK: true,
		},
		{
			name:     "an overrun cell of 1 flags overrun",
			row:      bandRow("7", bandAt(-48*time.Hour), "0", "1"),
			wantBand: 1, wantOverrun: true, wantOK: true,
		},
		{
			name:     "both cells of 1 flag both",
			row:      bandRow("7", bandAt(-48*time.Hour), "1", "1"),
			wantBand: 1, wantRejected: true, wantOverrun: true, wantOK: true,
		},
		{
			name:     "an outcome cell other than 1 is false",
			row:      bandRow("7", bandAt(-48*time.Hour), "true", "yes"),
			wantBand: 1, wantOK: true,
		},
		{
			name:     "blank outcome cells are false",
			row:      bandRow("7", bandAt(-48*time.Hour), "", ""),
			wantBand: 1, wantOK: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			band, rejected, overrun, ok := estimateBandOf(tt.row, bandNow)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if !tt.wantOK {
				return
			}
			if band != tt.wantBand {
				t.Errorf("band = %d, want %d (%q)", band, tt.wantBand, estimateBandNames[tt.wantBand])
			}
			if rejected != tt.wantRejected {
				t.Errorf("rejected = %v, want %v", rejected, tt.wantRejected)
			}
			if overrun != tt.wantOverrun {
				t.Errorf("overrun = %v, want %v", overrun, tt.wantOverrun)
			}
		})
	}
}

// bandRowsAt is n landing rows of the same estimate and outcome, all inside
// the window, for a case stated by its landing count.
func bandRowsAt(n int, minutes string) []Row {
	rows := make([]Row, n)
	for i := range rows {
		rows[i] = bandRow(minutes, bandAt(-48*time.Hour), "0", "0")
	}
	return rows
}

func TestBuildEstimateBands(t *testing.T) {
	t.Parallel()
	t.Run("counts and shares of a fixture across all five bands", func(t *testing.T) {
		t.Parallel()
		rows := []Row{
			// band 0: 4 landings, 1 rejected, 2 overrun
			bandRow("5", bandAt(-48*time.Hour), "1", "1"),
			bandRow("6", bandAt(-48*time.Hour), "0", "1"),
			bandRow("4", bandAt(-48*time.Hour), "0", "0"),
			bandRow("0.5", bandAt(-48*time.Hour), "0", "0"),
			// band 1: 5 landings, 2 rejected, 0 overrun
			bandRow("7", bandAt(-48*time.Hour), "1", "0"),
			bandRow("8", bandAt(-48*time.Hour), "1", "0"),
			bandRow("6.1", bandAt(-48*time.Hour), "0", "0"),
			bandRow("7.5", bandAt(-48*time.Hour), "0", "0"),
			bandRow("8", bandAt(-48*time.Hour), "0", "0"),
			// band 2: 2 landings, 0 rejected, 1 overrun
			bandRow("9", bandAt(-48*time.Hour), "0", "1"),
			bandRow("10", bandAt(-48*time.Hour), "0", "0"),
			// band 3: 4 landings, 4 rejected, 2 overrun
			bandRow("11", bandAt(-48*time.Hour), "1", "1"),
			bandRow("12", bandAt(-48*time.Hour), "1", "1"),
			bandRow("10.5", bandAt(-48*time.Hour), "1", "0"),
			bandRow("11", bandAt(-48*time.Hour), "1", "0"),
			// band 4: none counted; each row is skipped by estimateBandOf
			bandRow("13", bandAt(-29*24*time.Hour), "1", "1"),
			bandRow("fast", bandAt(-48*time.Hour), "1", "1"),
			bandRow("14", bandAt(time.Hour), "1", "1"),
		}
		got := BuildEstimateBands(rows, bandNow)
		want := []PanelBand{
			{Band: "6 min or under", Landings: 4, RejectedShare: 0.25, OverrunShare: 0.5, Thin: true},
			{Band: "6 to 8", Landings: 5, RejectedShare: 0.4, OverrunShare: 0, Thin: true},
			{Band: "8 to 10", Landings: 2, RejectedShare: 0, OverrunShare: 0.5, Thin: true},
			{Band: "10 to 12", Landings: 4, RejectedShare: 1, OverrunShare: 0.5, Thin: true},
			{Band: "over 12", Landings: 0, RejectedShare: 0, OverrunShare: 0, Thin: true},
		}
		if len(got) != len(want) {
			t.Fatalf("got %d bands, want %d", len(got), len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("band %d = %+v, want %+v", i, got[i], want[i])
			}
		}
	})

	t.Run("empty input gives five zero bands, all thin", func(t *testing.T) {
		t.Parallel()
		got := BuildEstimateBands(nil, bandNow)
		if len(got) != len(estimateBandNames) {
			t.Fatalf("got %d bands, want %d", len(got), len(estimateBandNames))
		}
		for i, b := range got {
			want := PanelBand{Band: estimateBandNames[i], Thin: true}
			if b != want {
				t.Errorf("band %d = %+v, want %+v", i, b, want)
			}
		}
	})

	thinTests := []struct {
		name     string
		landings int
		wantThin bool
	}{
		{name: "29 landings in a band is thin", landings: 29, wantThin: true},
		{name: "30 landings in a band is not thin", landings: 30, wantThin: false},
	}
	for _, tt := range thinTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// band 1 ("6 to 8") takes minutes 7
			got := BuildEstimateBands(bandRowsAt(tt.landings, "7"), bandNow)
			if got[1].Landings != tt.landings {
				t.Fatalf("Landings = %d, want %d", got[1].Landings, tt.landings)
			}
			if got[1].Thin != tt.wantThin {
				t.Errorf("Thin = %v, want %v", got[1].Thin, tt.wantThin)
			}
		})
	}
}
