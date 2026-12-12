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

func TestParseNotesRejections(t *testing.T) {
	t.Parallel()
	rej := func(attempt int, class, tail string) string {
		return land.FormatRejectionNote(land.RejectionNote{Attempt: attempt, Kind: class,
			Reason: "om requested changes (score 0.72, 6 finding(s))", GateTail: tail})
	}
	rejection := func(attempt int, class, stage string) Event {
		return Event{Kind: "reject", Attempt: attempt, Class: class, Stage: stage}
	}
	at := time.Date(2026, 12, 12, 10, 1, 0, 0, time.UTC)
	ready := land.ReadyNoteMarker + "\nBranch: b\nHead: h\nTarget: main\nWorker: rictus\nSubmitted: " +
		at.Format(time.RFC3339) + "\nGate: fail presubmit 2m, slot wait 0s\n  | make: *** [Makefile:323: lint] Error 1\n"
	tests := []struct {
		name, notes string
		want        []Event
	}{
		{"review rejection gives its attempt and class with no stage", rej(1, "review", ""), []Event{rejection(1, "review", "")}},
		{"gate rejection whose tail fails lint", rej(2, "gate", "make: *** [Makefile:323: lint] Error 1"), []Event{rejection(2, "gate", "lint")}},
		{"gate rejection whose tail fails the tests", rej(1, "gate", "--- FAIL: TestNoParallelTestsReachProcessGlobalSwaps (4.48s)"), []Event{rejection(1, "gate", "test")}},
		{"gate rejection whose tail fails integration vet", rej(1, "gate", "gate: FAILED at integration vet (exit 2)"), []Event{rejection(1, "gate", "integration vet")}},
		{"gate rejection whose tail fails the build", rej(1, "gate", "presubmit: FAILED at build"), []Event{rejection(1, "gate", "build")}},
		{"gate rejection whose tail fails errbranch", rej(1, "gate", "errbranch: the error return has no test"), []Event{rejection(1, "gate", "errbranch")}},
		{"gate rejection whose tail names no stage is other", rej(1, "gate", "some output nobody classified"), []Event{rejection(1, "gate", "other")}},
		{"gate rejection with no tail is none", rej(1, "gate", ""), []Event{rejection(1, "gate", "none")}},
		{"a rejection followed by a READY TO LAND block gives two events, the stage read only from the first block's lines", rej(1, "gate", "") + "\n" + ready,
			[]Event{rejection(1, "gate", "none"), {Kind: "ready", Worker: "rictus", Submitted: at,
				Gate: Gate{Present: true, Verdict: rehearsal.GateFail, WallKnown: true, Seconds: 120}}}},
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
