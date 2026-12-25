package health

import "time"

// ReportFor judges the given batteries the way Report judges Batteries, so a
// test can judge a made-up battery without a row in the production table.
func ReportFor(batteries []Battery, cfg Config, inputs map[string]Input, ledger map[string]int, now time.Time) []Row {
	rows := make([]Row, 0, len(batteries))
	for _, b := range batteries {
		rows = append(rows, judge(b, cfg, inputs[b.Name], ledger, now))
	}
	return rows
}
