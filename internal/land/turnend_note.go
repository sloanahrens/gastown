package land

import (
	"fmt"
	"strings"
	"time"
)

// TurnEndMarker opens the notes block a seat writes to say how its turn ended.
const TurnEndMarker = "TURN END"

// TurnEndNote is the end of one seat's turn; it outlives the sandbox that
// writes it, so the daemon reads the facts from the bead note.
type TurnEndNote struct {
	Seat    string
	State   string
	Exit    string
	Cleanup string
	Ended   time.Time
}

// FormatTurnEndNote renders the TURN END block for n, every string through
// NoteField so no value can add a line the parser reads.
func FormatTurnEndNote(n TurnEndNote) string {
	return fmt.Sprintf("%s\nSeat: %s\nState: %s\nExit: %s\nCleanup: %s\nEnded: %s",
		TurnEndMarker, NoteField(n.Seat), NoteField(n.State), NoteField(n.Exit),
		NoteField(n.Cleanup), n.Ended.UTC().Format(time.RFC3339))
}

// ParseTurnEndNote reads the last TURN END block in notes whose Seat equals
// seat. A later block of another seat says nothing about this one; a block with
// no Seat or an unreadable Ended never matches, so an empty seat matches none.
func ParseTurnEndNote(notes, seat string) (n TurnEndNote, ok bool) {
	lines := strings.Split(notes, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) != TurnEndMarker {
			continue
		}
		if block, blockOK := parseTurnEndBlock(lines[i+1:]); blockOK && block.Seat == seat {
			n, ok = block, true
		}
	}
	return n, ok
}

// parseTurnEndBlock reads one block, ending at the first line with no colon or
// a repeated key the way ParseReadyNote ends a block.
func parseTurnEndBlock(lines []string) (TurnEndNote, bool) {
	fields := make(map[string]string)
	for _, line := range lines {
		key, value, cut := strings.Cut(line, ":")
		if !cut {
			break
		}
		key = strings.ToLower(strings.TrimSpace(key))
		if _, dup := fields[key]; dup {
			break
		}
		fields[key] = strings.TrimSpace(value)
	}
	at, err := time.Parse(time.RFC3339, fields["ended"])
	n := TurnEndNote{Seat: fields["seat"], State: fields["state"], Exit: fields["exit"], Cleanup: fields["cleanup"], Ended: at}
	if n.Seat == "" || err != nil {
		return TurnEndNote{}, false
	}
	return n, true
}
