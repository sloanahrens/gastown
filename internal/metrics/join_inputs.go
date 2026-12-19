package metrics

// joinInputs holds what the joins that follow Join read. Its callers fill it
// from their loaders; apply reads no file, so the same joins can run over rows
// for beads that never landed.
type joinInputs struct {
	peaks     []Peak
	changes   []BeadChangeRow
	reviews   map[string][]ReviewRound
	ciFails   map[string]CIFailures
	respawns  map[string]int
	helps     map[string]int
	workUsage map[string]WorkUsage
}

// apply runs the joins that follow Join over rows, in the order RunAnalysis
// applies them, and returns the joined header and rows. No join writes to its
// input rows; one with nothing to add returns them as they were.
func (j joinInputs) apply(header []string, rows []Row) ([]string, []Row) {
	header, rows = JoinPeaks(header, rows, j.peaks)
	header, rows = JoinSpec(header, rows, j.changes)
	header, rows = JoinShape(header, rows, j.changes)
	if len(j.changes) == 0 {
		// JoinShape leaves the header alone with no rows, but the six shape
		// columns belong to the schema whether or not the archive answered.
		header = append(header, shapeColumns...)
	}
	header, rows = JoinGate(header, rows)
	header, rows = JoinReviews(header, rows, j.reviews)
	header, rows = JoinCIFailures(header, rows, j.ciFails)
	header, rows = JoinRespawns(header, rows, j.respawns)
	header, rows = JoinHelps(header, rows, j.helps)
	return JoinWorkUsage(header, rows, j.workUsage)
}
