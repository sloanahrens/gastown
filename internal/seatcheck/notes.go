package seatcheck

import (
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/rehearsal"
)

// Gate is a READY TO LAND block's Gate line: present, passing, its wall in seconds.
type Gate struct {
	Present, Pass bool
	Seconds       float64
}

// Event is one landing event a bead's notes record.
type Event struct {
	Kind      string
	Worker    string
	Submitted time.Time
	Gate      Gate
}

// ParseNotes reads one bead's notes as events, one per READY TO LAND block, in note order; a block land.ParseReadyNote rejects gives no event.
func ParseNotes(notes string) []Event {
	var events []Event
	for _, block := range strings.Split(notes, land.ReadyNoteMarker+"\n")[1:] {
		w, ok := land.ParseReadyNote(land.ReadyNoteMarker + "\n" + block)
		if !ok {
			continue
		}
		events = append(events, Event{Kind: "ready", Worker: w.Worker, Submitted: w.Submitted, Gate: blockGate(block)})
	}
	return events
}

// blockGate reads a block's Gate line, whose wall sits in the third field after the verdict and step; a block without the line has none.
func blockGate(block string) Gate {
	for _, line := range strings.Split(block, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			break
		}
		if !strings.EqualFold(strings.TrimSpace(key), "gate") {
			continue
		}
		g := Gate{Present: true}
		fields := strings.Fields(value)
		if len(fields) > 0 {
			g.Pass = fields[0] == rehearsal.GatePass
		}
		if len(fields) >= 3 {
			if secs, ok := rehearsal.WallSeconds(fields[2]); ok {
				g.Seconds = secs
			}
		}
		return g
	}
	return Gate{}
}
