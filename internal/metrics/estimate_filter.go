package metrics

import "strconv"

// underEstimate keeps the rows whose sp_minutes is a number below minutes, in
// their given order, for the box search under an estimate bound. A zero bound
// keeps every row, so the filter is off; under a positive bound a row whose
// sp_minutes is empty or unparsable is dropped because it cannot be shown to be
// under the bound. The rows are not changed.
func underEstimate(rows []Row, minutes float64) []Row {
	if minutes == 0 {
		return rows
	}
	var kept []Row
	for _, row := range rows {
		m, err := strconv.ParseFloat(row["sp_minutes"], 64)
		if err == nil && m < minutes {
			kept = append(kept, row)
		}
	}
	return kept
}
