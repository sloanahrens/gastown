package seatcheck

import (
	"reflect"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/land"
)

func TestParseNotes(t *testing.T) {
	t.Parallel()
	at := func(min int) time.Time { return time.Date(2026, 12, 12, 10, min, 0, 0, time.UTC) }
	block := func(worker string, min int, gate string) string {
		return land.ReadyNoteMarker + "\nBranch: b\nHead: h\nTarget: main\nWorker: " + worker +
			"\nSubmitted: " + at(min).Format(time.RFC3339) + gate + "\n"
	}
	tests := []struct {
		name, notes string
		want        []Event
	}{
		{"passing gate gives its verdict and wall", block("rictus", 1, "\nGate: pass presubmit 3m5s, slot wait 0s"),
			[]Event{{Kind: "ready", Worker: "rictus", Submitted: at(1), Gate: Gate{Present: true, Pass: true, Seconds: 185}}}},
		{"no gate line leaves the gate absent", block("rictus", 2, ""),
			[]Event{{Kind: "ready", Worker: "rictus", Submitted: at(2)}}},
		{"failing gate gives its verdict and wall", block("rictus", 3, "\nGate: fail presubmit 2m3s, slot wait 0s"),
			[]Event{{Kind: "ready", Worker: "rictus", Submitted: at(3), Gate: Gate{Present: true, Seconds: 123}}}},
		{"two blocks give two events in note order", block("first", 4, "\nGate: pass presubmit 1m, slot wait 0s") + block("second", 5, ""),
			[]Event{{Kind: "ready", Worker: "first", Submitted: at(4), Gate: Gate{Present: true, Pass: true, Seconds: 60}}, {Kind: "ready", Worker: "second", Submitted: at(5)}}},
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
