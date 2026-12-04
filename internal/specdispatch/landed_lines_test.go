package specdispatch

import "testing"

// The band edges are half-open: 5 opens the 5 to 7 band and 4.99 stays in the
// first.
func TestLandedLinesFindsTheBand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		minutes float64
		want    LinesBand
	}{
		{0, LinesBand{0, 5, 70, 2, 4, 9, 27}},
		{4.99, LinesBand{0, 5, 70, 2, 4, 9, 27}},
		{5, LinesBand{5, 7, 153, 8, 30, 49, 60}},
		{7, LinesBand{7, 9, 685, 45, 66, 94, 131}},
		{9, LinesBand{9, 10, 529, 70, 99, 134, 174}},
		{10, LinesBand{10, 12, 100, 100, 140, 183, 230}},
		{12, LinesBand{12, 16, 76, 139, 256, 475, 859}},
		{15.99, LinesBand{12, 16, 76, 139, 256, 475, 859}},
	} {
		got, found := LandedLines(tc.minutes)
		if !found || got != tc.want {
			t.Errorf("LandedLines(%v) = %+v, found %v; want %+v", tc.minutes, got, found, tc.want)
		}
	}
}

// The table stops below 0 and at 16 and above.
func TestLandedLinesOutsideTheTable(t *testing.T) {
	t.Parallel()
	for _, minutes := range []float64{-1, 16, 20} {
		if _, found := LandedLines(minutes); found {
			t.Errorf("LandedLines(%v) found a band, want none", minutes)
		}
	}
}

// LineFloor is the band median the sp-minutes label reads; a missing, unreadable
// or disagreeing label, or minutes past the table, gives no floor.
func TestLineFloor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		labels []string
		want   int
		found  bool
	}{
		{[]string{"sp-minutes:8"}, 66, true},
		{[]string{"sp-minutes:9.5"}, 99, true},
		{[]string{"sp-minutes:10.5"}, 140, true},
		{[]string{"sp:5", "bird-filed"}, 0, false},
		{[]string{"sp-minutes:abc"}, 0, false},
		{[]string{"sp-minutes:8", "sp-minutes:9.5"}, 0, false},
		{[]string{"sp-minutes:16"}, 0, false},
	} {
		got, found := LineFloor(tc.labels)
		if found != tc.found || got != tc.want {
			t.Errorf("LineFloor(%q) = %d, found %v; want %d, found %v", tc.labels, got, found, tc.want, tc.found)
		}
	}
}
