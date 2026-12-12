package seatcheck

import (
	"reflect"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/rehearsal"
)

func TestParseNotes(t *testing.T) {
	t.Parallel()
	at := func(min int) time.Time { return time.Date(2026, 12, 12, 10, min, 0, 0, time.UTC) }
	block := func(worker string, min int, gate string) string {
		return land.ReadyNoteMarker + "\nBranch: b\nHead: h\nTarget: main\nWorker: " + worker +
			"\nSubmitted: " + at(min).Format(time.RFC3339) + gate + "\n"
	}
	ready := func(worker string, min int, gate Gate) Event {
		return Event{Kind: "ready", Worker: worker, Submitted: at(min), Gate: gate}
	}
	tests := []struct {
		name, notes string
		want        []Event
	}{
		{"pass with a readable wall gives its wall", block("rictus", 1, "\nGate: pass presubmit 3m5s, slot wait 0s"),
			[]Event{ready("rictus", 1, Gate{Present: true, Verdict: rehearsal.GatePass, WallKnown: true, Seconds: 185})}},
		{"pass with an unreadable wall has its wall unknown", block("rictus", 1, "\nGate: pass presubmit soon, slot wait 0s"),
			[]Event{ready("rictus", 1, Gate{Present: true, Verdict: rehearsal.GatePass})}},
		{"pass with only two fields has its wall unknown", block("rictus", 1, "\nGate: pass presubmit"),
			[]Event{ready("rictus", 1, Gate{Present: true, Verdict: rehearsal.GatePass})}},
		{"fail with a readable wall gives its wall", block("rictus", 3, "\nGate: fail presubmit 2m3s, slot wait 0s"),
			[]Event{ready("rictus", 3, Gate{Present: true, Verdict: rehearsal.GateFail, WallKnown: true, Seconds: 123})}},
		{"fail with an unreadable wall has its wall unknown", block("rictus", 3, "\nGate: fail presubmit soon, slot wait 0s"),
			[]Event{ready("rictus", 3, Gate{Present: true, Verdict: rehearsal.GateFail})}},
		{"skipped gate is other with its wall unknown", block("rictus", 3, "\nGate: skipped (--pre-verified)"),
			[]Event{ready("rictus", 3, Gate{Present: true, Verdict: "other"})}},
		{"no gate line leaves the gate absent", block("rictus", 2, ""),
			[]Event{ready("rictus", 2, Gate{})}},
		{"two blocks give two events in note order", block("first", 4, "\nGate: pass presubmit 1m, slot wait 0s") + block("second", 5, ""),
			[]Event{ready("first", 4, Gate{Present: true, Verdict: rehearsal.GatePass, WallKnown: true, Seconds: 60}), ready("second", 5, Gate{})}},
		{"notes with no block give no events", "a comment with no marker\n", nil},
		{"a block ParseReadyNote rejects gives no event", land.ReadyNoteMarker + "\nBranch: b\nWorker: rictus\n", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := ParseNotes(tt.notes); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("ParseNotes(%q) = %+v, want %+v", tt.notes, got, tt.want)
			}
		})
	}
}

func TestWallSeconds(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, field string
		want        float64
		wantOK      bool
	}{
		{"plain duration is read in seconds", "3m5s", 185, true},
		{"trailing comma is trimmed before the duration", "3m5s,", 185, true},
		{"negative duration is not readable", "-3m", 0, false},
		{"non-duration is not readable", "soon", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := rehearsal.WallSeconds(tt.field)
			if got != tt.want || ok != tt.wantOK {
				t.Errorf("WallSeconds(%q) = %v, %v; want %v, %v", tt.field, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}
