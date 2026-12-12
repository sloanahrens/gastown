package seatcheck

import "time"

// FactsFor returns a closed bead's BeadFacts, or false when notes hold no READY TO LAND block.
func FactsFor(id, notes string, closed time.Time) (BeadFacts, bool) {
	events := ParseNotes(notes)
	for _, e := range events {
		if e.Kind == "ready" {
			return BeadFacts{ID: id, Events: events, FirstSubmitted: e.Submitted, Landed: closed}, true
		}
	}
	return BeadFacts{}, false
}
