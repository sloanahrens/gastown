package seatcheck

import (
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/rehearsal"
)

// gateOther is the Verdict of a Gate line whose verdict word is neither pass nor fail.
const gateOther = "other"

// Gate is a READY TO LAND block's Gate line: its verdict, and its wall in seconds when WallKnown is true.
type Gate struct {
	Present   bool
	Verdict   string
	WallKnown bool
	Seconds   float64
}

// Event is one landing event a bead's notes record.
type Event struct {
	Kind      string
	Worker    string
	Submitted time.Time
	Gate      Gate
}

// ParseNotes returns one Event per READY TO LAND block in notes, in note order.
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

// blockGate reads a block's Gate line: the verdict word, then the wall in the third field, which sets WallKnown only when it parses.
func blockGate(block string) Gate {
	for _, line := range strings.Split(block, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			break
		}
		if !strings.EqualFold(strings.TrimSpace(key), "gate") {
			continue
		}
		g := Gate{Present: true, Verdict: gateOther}
		fields := strings.Fields(value)
		if len(fields) > 0 && (fields[0] == rehearsal.GatePass || fields[0] == rehearsal.GateFail) {
			g.Verdict = fields[0]
		}
		if len(fields) >= 3 {
			if secs, ok := rehearsal.WallSeconds(fields[2]); ok {
				g.WallKnown, g.Seconds = true, secs
			}
		}
		return g
	}
	return Gate{}
}
