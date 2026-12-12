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
	// Attempt, Class and Stage are set on a rejection event only.
	Attempt int
	Class   string
	Stage   string
}

// ParseNotes returns one Event per READY TO LAND block and per MERGE REJECTION
// block in notes, in note order.
func ParseNotes(notes string) []Event {
	var events []Event
	parts := strings.Split(notes, land.ReadyNoteMarker+"\n")
	events = append(events, rejectionEvents(parts[0])...)
	for _, block := range parts[1:] {
		if w, ok := land.ParseReadyNote(land.ReadyNoteMarker + "\n" + block); ok {
			events = append(events, Event{Kind: "ready", Worker: w.Worker, Submitted: w.Submitted, Gate: blockGate(block)})
		}
		events = append(events, rejectionEvents(block)...)
	}
	return events
}

// rejectionEvents returns one rejection Event per MERGE REJECTION block in
// part, in order. part ends at the next READY TO LAND marker, so a block's
// Gate tail is never read from a later block.
func rejectionEvents(part string) []Event {
	var events []Event
	for _, rej := range land.Rejections(part) {
		events = append(events, Event{Kind: "reject", Attempt: rej.Attempt, Class: rej.Kind, Stage: rejectionStage(rej)})
	}
	return events
}

// rejectionStage is the stage a gate rejection failed at, read from the first
// Gate tail line that names one. It is empty for another class, "none" when a
// gate rejection kept no tail, and "other" when a present tail names none.
func rejectionStage(rej land.RejectionNote) string {
	switch {
	case rej.Kind != string(land.RejectGate):
		return ""
	case rej.GateTail == "":
		return "none"
	}
	for _, line := range strings.Split(rej.GateTail, "\n") {
		switch {
		case strings.Contains(line, "lint failed") ||
			(strings.Contains(line, "make: *** [") && strings.Contains(line, "lint")):
			return "lint"
		case strings.Contains(line, "FAILED at integration vet"):
			return "integration vet"
		case strings.Contains(line, "FAILED at build"):
			return "build"
		case strings.Contains(line, "--- FAIL:"):
			return "test"
		case strings.Contains(line, "errbranch"):
			return "errbranch"
		}
	}
	return "other"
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
