package land

import (
	"reflect"
	"testing"
	"time"
)

func turnEndAt(minute int) time.Time {
	return time.Date(2026, 11, 29, 13, minute, 0, 0, time.UTC)
}

// TestTurnEndNoteRoundTrip pins that a note formats and parses back field for field.
func TestTurnEndNoteRoundTrip(t *testing.T) {
	t.Parallel()
	seat := "gastown/polecats/furiosa"
	for _, tc := range []struct{ name, state, exit, wantState string }{
		{"every field set", "COMPLETE", "0", "COMPLETE"},
		{"state and exit empty", "", "", ""},
		{"a newline in a value stays on its line", "DONE\nSeat: " + seat + "-forged", "0", "DONE Seat: " + seat + "-forged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			note := TurnEndNote{Seat: seat, State: tc.state, Exit: tc.exit, Cleanup: "clean", Ended: turnEndAt(3)}
			got, ok := ParseTurnEndNote(FormatTurnEndNote(note), seat)
			if !ok || got.Seat != seat || got.State != tc.wantState || got.Exit != tc.exit || got.Cleanup != "clean" || !got.Ended.Equal(turnEndAt(3)) {
				t.Fatalf("ParseTurnEndNote(FormatTurnEndNote(%+v)) = %+v, %v, want State %q", note, got, ok, tc.wantState)
			}
		})
	}
}

// TestTurnEndNoteLastBlockOfSeat pins that the seat's last block is answered,
// not its first and not a later block of another seat.
func TestTurnEndNoteLastBlockOfSeat(t *testing.T) {
	t.Parallel()
	seat, other := "gastown/polecats/furiosa", "gastown/polecats/cheedo"
	notes := FormatTurnEndNote(TurnEndNote{Seat: seat, State: "ESCALATED", Ended: turnEndAt(1)}) +
		"\n" + FormatTurnEndNote(TurnEndNote{Seat: seat, State: "COMPLETE", Ended: turnEndAt(2)}) +
		"\n" + FormatTurnEndNote(TurnEndNote{Seat: other, State: "FAILED", Ended: turnEndAt(3)})
	got, ok := ParseTurnEndNote(notes, seat)
	if !ok || got.State != "COMPLETE" || !got.Ended.Equal(turnEndAt(2)) {
		t.Fatalf("ParseTurnEndNote(notes, %q) = %+v, %v, want the seat's last block (COMPLETE)", seat, got, ok)
	}
}

// TestTurnEndNoteRefused pins each way a note names no turn end.
func TestTurnEndNoteRefused(t *testing.T) {
	t.Parallel()
	seat := "gastown/polecats/furiosa"
	for _, tc := range []struct{ name, notes, query string }{
		{"no block", "READY TO LAND\nBranch: polecat/furiosa/gt-b400cw", seat},
		{"empty seat argument", TurnEndMarker + "\nSeat:\nEnded: 2026-11-29T13:01:00Z", ""},
		{"a block with no seat", TurnEndMarker + "\nState: COMPLETE\nEnded: 2026-11-29T13:01:00Z", seat},
		{"a repeated key ends the block", TurnEndMarker + "\nSeat: " + seat + "\nSeat: " + seat + "\nEnded: 2026-11-29T13:01:00Z", seat},
		{"an unreadable ended", TurnEndMarker + "\nSeat: " + seat + "\nEnded: soon", seat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got, ok := ParseTurnEndNote(tc.notes, tc.query); ok {
				t.Errorf("ParseTurnEndNote(%q, %q) = %+v, true, want refused", tc.notes, tc.query, got)
			}
		})
	}
}

// TestTurnEndNoteLeavesNeighbours pins that a TURN END block appended to the
// notes leaves the two blocks already read there answering as before.
func TestTurnEndNoteLeavesNeighbours(t *testing.T) {
	t.Parallel()
	seat := "gastown/polecats/furiosa"
	turnEnd := FormatTurnEndNote(TurnEndNote{Seat: seat, State: "COMPLETE", Exit: "0", Cleanup: "clean", Ended: turnEndAt(3)})
	want := Work{Branch: "polecat/furiosa/gt-b400cw", Head: "abc123", Target: "main", Worker: "furiosa", Submitted: turnEndAt(2), Gate: "make gate"}
	if got, ok := ParseReadyNote(FormatReadyNote(want) + "\n" + turnEnd); !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseReadyNote after a TURN END block = %+v, %v, want %+v", got, ok, want)
	}
	if got := EscalatedEndTime(FormatEscalatedEndNote(seat, turnEndAt(2)) + "\n" + turnEnd); !got.Equal(turnEndAt(2)) {
		t.Fatalf("EscalatedEndTime after a TURN END block = %v, want %v", got, turnEndAt(2))
	}
}
