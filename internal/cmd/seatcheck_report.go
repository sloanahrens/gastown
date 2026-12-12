package cmd

import (
	"fmt"
	"io"
	"time"

	"github.com/steveyegge/gastown/internal/seatcheck"
)

// seatCheckBead is one closed bead a listing returns.
type seatCheckBead struct {
	ID, Notes string
	Closed    time.Time
}

// runSeatCheckReport writes the trial table built from the listed beads, then
// the count of beads skipped for having no READY TO LAND block.
func runSeatCheckReport(list func(since time.Time) ([]seatCheckBead, error), since, switchAt time.Time, out io.Writer) error {
	beads, err := list(since)
	if err != nil {
		return fmt.Errorf("list closed beads since %s: %w", since.Format(time.RFC3339), err)
	}
	var facts []seatcheck.BeadFacts
	skipped := 0
	for _, b := range beads {
		f, ok := seatcheck.FactsFor(b.ID, b.Notes, b.Closed)
		if !ok {
			skipped++
			continue
		}
		facts = append(facts, f)
	}
	report := seatcheck.Render(seatcheck.Build(facts, switchAt)) + fmt.Sprintf("skipped %d\n", skipped)
	if _, err := io.WriteString(out, report); err != nil {
		return fmt.Errorf("write seat check report: %w", err)
	}
	return nil
}
