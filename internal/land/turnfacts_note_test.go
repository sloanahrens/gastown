package land

import "testing"

// TestTurnFactsNoteSkipsCleanupOnly pins that a cleanup-only block a gt done
// writes after failing early does not hide the full block before it.
func TestTurnFactsNoteSkipsCleanupOnly(t *testing.T) {
	t.Parallel()
	seat := "gastown/polecats/furiosa"
	full := TurnEndNote{Seat: seat, State: "COMPLETE", Exit: "0", Cleanup: "clean", Ended: turnEndAt(3)}
	cleanupOnly := TurnEndNote{Seat: seat, Ended: turnEndAt(5)}
	got, ok := ParseTurnFactsNote(FormatTurnEndNote(full)+"\n"+FormatTurnEndNote(cleanupOnly), seat)
	if !ok || got.Seat != seat || got.State != "COMPLETE" || got.Exit != "0" || got.Cleanup != "clean" || !got.Ended.Equal(full.Ended) {
		t.Fatalf("ParseTurnFactsNote(full then cleanup-only) = %+v, %v, want the full block %+v", got, ok, full)
	}
}

// TestTurnFactsNotePicks pins which block counts: State or Exit set, the later of two, never another seat's.
func TestTurnFactsNotePicks(t *testing.T) {
	t.Parallel()
	seat, other := "gastown/polecats/furiosa", "gastown/polecats/cheedo"
	for _, tc := range []struct {
		name  string
		first TurnEndNote
		later TurnEndNote
		want  TurnEndNote
	}{
		{
			name:  "exit set and state empty counts",
			first: TurnEndNote{Seat: seat, State: "COMPLETE", Exit: "0", Ended: turnEndAt(1)},
			later: TurnEndNote{Seat: seat, Exit: "17", Ended: turnEndAt(2)},
			want:  TurnEndNote{Seat: seat, Exit: "17", Ended: turnEndAt(2)},
		},
		{
			name:  "state set and exit empty counts",
			first: TurnEndNote{Seat: seat, State: "COMPLETE", Exit: "0", Ended: turnEndAt(1)},
			later: TurnEndNote{Seat: seat, State: "DEFERRED", Ended: turnEndAt(2)},
			want:  TurnEndNote{Seat: seat, State: "DEFERRED", Ended: turnEndAt(2)},
		},
		{
			name:  "the later counting block wins",
			first: TurnEndNote{Seat: seat, State: "COMPLETE", Exit: "0", Ended: turnEndAt(1)},
			later: TurnEndNote{Seat: seat, State: "FAILED", Exit: "1", Cleanup: "kept", Ended: turnEndAt(2)},
			want:  TurnEndNote{Seat: seat, State: "FAILED", Exit: "1", Cleanup: "kept", Ended: turnEndAt(2)},
		},
		{
			name:  "a later block of another seat is not the turn",
			first: TurnEndNote{Seat: seat, State: "COMPLETE", Exit: "0", Cleanup: "clean", Ended: turnEndAt(1)},
			later: TurnEndNote{Seat: other, State: "COMPLETE", Exit: "0", Ended: turnEndAt(2)},
			want:  TurnEndNote{Seat: seat, State: "COMPLETE", Exit: "0", Cleanup: "clean", Ended: turnEndAt(1)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			notes := FormatTurnEndNote(tc.first) + "\n" + FormatTurnEndNote(tc.later)
			got, ok := ParseTurnFactsNote(notes, seat)
			if !ok || got.Seat != tc.want.Seat || got.State != tc.want.State || got.Exit != tc.want.Exit || got.Cleanup != tc.want.Cleanup || !got.Ended.Equal(tc.want.Ended) {
				t.Fatalf("ParseTurnFactsNote(%q, %q) = %+v, %v, want %+v", notes, seat, got, ok, tc.want)
			}
		})
	}
}

// TestTurnFactsNoteRefused pins each way a note names no turn of this seat.
func TestTurnFactsNoteRefused(t *testing.T) {
	t.Parallel()
	seat, other := "gastown/polecats/furiosa", "gastown/polecats/cheedo"
	cleanupOnly := FormatTurnEndNote(TurnEndNote{Seat: seat, Cleanup: "none", Ended: turnEndAt(1)}) +
		"\n" + FormatTurnEndNote(TurnEndNote{Seat: seat, Ended: turnEndAt(2)})
	for _, tc := range []struct{ name, notes, query string }{
		{"no block", "READY TO LAND\nBranch: polecat/furiosa/gt-59sqz8", seat},
		{"cleanup-only blocks alone", cleanupOnly, seat},
		{"a counting block of another seat only", FormatTurnEndNote(TurnEndNote{Seat: other, State: "COMPLETE", Ended: turnEndAt(3)}), seat},
		{"empty seat argument", FormatTurnEndNote(TurnEndNote{Seat: seat, State: "COMPLETE", Ended: turnEndAt(3)}), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got, ok := ParseTurnFactsNote(tc.notes, tc.query); ok {
				t.Errorf("ParseTurnFactsNote(%q, %q) = %+v, true, want refused", tc.notes, tc.query, got)
			}
		})
	}
}
