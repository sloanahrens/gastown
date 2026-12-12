package seatcheck

import (
	"fmt"
	"maps"
	"slices"
	"strings"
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

	// WallMeanMin and WallP90Min cover the known walls; MedianToLandMin is in minutes.
	WallMeanMin, WallP90Min, MedianToLandMin float64
}

// Build groups beads by period (landed before switchAt is before) and arm
// (checked when the last READY TO LAND event has a Gate line). A group with
// no beads has no row.
func Build(beads []BeadFacts, switchAt time.Time) []Row {
	type key struct{ period, arm string }
	groups := map[key]*Row{}
	walls, toLand := map[key][]float64{}, map[key][]float64{}
	for _, b := range beads {
		period, arm := "after", "unchecked"
		if b.Landed.Before(switchAt) {
			period = "before"
		}
		gate := lastGate(b.Events)
		if gate.Present {
			arm = "checked"
		}
		k := key{period, arm}
		if gate.Present && gate.WallKnown {
			walls[k] = append(walls[k], gate.Seconds/60)
		}
		if !b.FirstSubmitted.IsZero() {
			toLand[k] = append(toLand[k], b.Landed.Sub(b.FirstSubmitted).Minutes())
		}
		r := groups[k]
		if r == nil {
			r = &Row{Period: period, Arm: arm, GateRejections: map[string]int{}, GateRejectionsPerBead: map[string]float64{}}
			groups[k] = r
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
			r.WallMeanMin, r.WallP90Min, _ = summarize(walls[key{period, arm}])
			_, _, r.MedianToLandMin = summarize(toLand[key{period, arm}])
			rows = append(rows, *r)
		}
	}
	return rows
}

// lastGate returns the Gate of the last READY TO LAND event, or the zero Gate when there is none.
func lastGate(events []Event) Gate {
	var last Gate
	for _, e := range events {
		if e.Kind == "ready" {
			last = e.Gate
		}
	}
	return last
}

// summarize returns the mean, the nearest-rank p90 and the median of xs; each is 0 for an empty xs.
func summarize(xs []float64) (mean, p90, median float64) {
	s := slices.Sorted(slices.Values(xs))
	n := len(s)
	if n == 0 {
		return 0, 0, 0
	}
	for _, x := range s {
		mean += x
	}
	mean /= float64(n)
	median = (s[(n-1)/2] + s[n/2]) / 2
	return mean, s[(9*n+9)/10-1], median
}

// Render prints one line per row. A zero minute figure prints n/a, since a real wall or landing time is never zero.
func Render(rows []Row) string {
	var b strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&b, "%s %s beads=%d submissions=%d review=%d gate-visible=%d gate-other=%d ",
			r.Period, r.Arm, r.Beads, r.Submissions, r.Review, r.GateVisible, r.GateOther)
		if r.Small {
			b.WriteString("n<5 ")
		} else {
			fmt.Fprintf(&b, "submissions/bead=%.2f review/bead=%.2f ", r.SubmissionsPerBead, r.ReviewPerBead)
			for _, stage := range slices.Sorted(maps.Keys(r.GateRejectionsPerBead)) {
				fmt.Fprintf(&b, "gate-%s/bead=%.2f ", stage, r.GateRejectionsPerBead[stage])
			}
		}
		if r.Arm == "checked" {
			fmt.Fprintf(&b, "wall-mean=%s wall-p90=%s ", minutes(r.WallMeanMin), minutes(r.WallP90Min))
		}
		fmt.Fprintf(&b, "median-to-land=%s\n", minutes(r.MedianToLandMin))
	}
	return b.String()
}

// minutes prints v in minutes with one decimal, or n/a for zero.
func minutes(v float64) string {
	if v == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.1fm", v)
}
