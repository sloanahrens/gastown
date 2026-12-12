package seatcheck

import (
	"time"

	"github.com/steveyegge/gastown/internal/land"
)

// BeadFacts is one landed bead: its events, its first submission and its landing time.
type BeadFacts struct {
	ID             string
	Events         []Event
	FirstSubmitted time.Time
	Landed         time.Time
}

const smallGroup = 5

// Row is one period and arm group. The per-bead rates divide by Beads; a Small row has none.
type Row struct {
	Period, Arm            string
	Beads                  int
	Small                  bool
	Submissions            int
	SubmissionsPerBead     float64
	Review                 int
	ReviewPerBead          float64
	GateRejections         map[string]int
	GateRejectionsPerBead  map[string]float64
	GateVisible, GateOther int
}

// Build groups beads by period (landed before switchAt is before) and arm
// (checked when the last READY TO LAND event has a Gate line). A group with
// no beads has no row.
func Build(beads []BeadFacts, switchAt time.Time) []Row {
	type key struct{ period, arm string }
	groups := map[key]*Row{}
	for _, b := range beads {
		period, arm := "after", "unchecked"
		if b.Landed.Before(switchAt) {
			period = "before"
		}
		if checked(b.Events) {
			arm = "checked"
		}
		r := groups[key{period, arm}]
		if r == nil {
			r = &Row{Period: period, Arm: arm, GateRejections: map[string]int{}, GateRejectionsPerBead: map[string]float64{}}
			groups[key{period, arm}] = r
		}
		r.Beads++
		for _, e := range b.Events {
			switch {
			case e.Kind == "ready":
				r.Submissions++
			case e.Kind == "reject" && e.Class == string(land.RejectReview):
				r.Review++
			case e.Kind == "reject" && e.Class == string(land.RejectGate):
				r.GateRejections[e.Stage]++
				switch e.Stage {
				case "lint", "integration vet", "build", "test", "errbranch":
					r.GateVisible++
				default:
					r.GateOther++
				}
			}
		}
	}
	var rows []Row
	for _, period := range []string{"before", "after"} {
		for _, arm := range []string{"unchecked", "checked"} {
			r := groups[key{period, arm}]
			if r == nil {
				continue
			}
			r.Small = r.Beads < smallGroup
			if !r.Small {
				r.SubmissionsPerBead = float64(r.Submissions) / float64(r.Beads)
				r.ReviewPerBead = float64(r.Review) / float64(r.Beads)
				for stage, n := range r.GateRejections {
					r.GateRejectionsPerBead[stage] = float64(n) / float64(r.Beads)
				}
			}
			rows = append(rows, *r)
		}
	}
	return rows
}

// checked reports whether the last READY TO LAND event carries a Gate line.
func checked(events []Event) bool {
	last := false
	for _, e := range events {
		if e.Kind == "ready" {
			last = e.Gate.Present
		}
	}
	return last
}
