package specdispatch

// landedLines is the added lines beads landed with, grouped by the minutes
// their bead was estimated at (gt-ysvmfw). It is measured from 1509 gastown
// landings of beads filed after 2026-11-27 05:57Z that carry both an sp-minutes
// label and added lines (git show --numstat -M of each landing commit and the
// current sp-minutes label), on 2026-12-04, and recorded on gt-gi7uir. A band
// holds minutes from MinMinutes up to, not including, MaxMinutes. The 0 to 5 and
// 12 to 16 rows are the old ones: their new samples had fewer than 30 landings.
// Recalibrate from the landings table when the estimator changes.
var landedLines = []LinesBand{
	{0, 5, 70, 2, 4, 9, 27},
	{5, 7, 153, 8, 30, 49, 60},
	{7, 9, 685, 45, 66, 94, 131},
	{9, 10, 529, 70, 99, 134, 174},
	{10, 12, 100, 100, 140, 183, 230},
	{12, 16, 76, 139, 256, 475, 859},
}

// LinesBand is one row of the landed-lines table: the N landings whose
// estimate fell in [MinMinutes, MaxMinutes), and their added lines at the P25,
// Median, P75 and P90 percentiles.
type LinesBand struct {
	MinMinutes, MaxMinutes   float64
	N, P25, Median, P75, P90 int
}

// LandedLines returns the band holding minutes; found is false below 0 and at
// 16 and above, where the table does not reach.
func LandedLines(minutes float64) (LinesBand, bool) {
	for _, band := range landedLines {
		if minutes >= band.MinMinutes && minutes < band.MaxMinutes {
			return band, true
		}
	}
	return LinesBand{}, false
}

// LineFloor is the Median of the band the bead's sp-minutes estimate reads
// (advice.go). found is false when no estimate reads or the minutes fall outside
// the table, so the gate reads no floor rather than a guessed one.
func LineFloor(labels []string) (int, bool) {
	minutes, ok := spMinutes(labels)
	if !ok {
		return 0, false
	}
	band, ok := LandedLines(minutes)
	if !ok {
		return 0, false
	}
	return band.Median, true
}
