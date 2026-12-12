package seatcheck

import (
	"reflect"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/land"
)

func TestFactsFor(t *testing.T) {
	t.Parallel()
	at := func(min int) time.Time { return time.Date(2026, 12, 12, 10, min, 0, 0, time.UTC) }
	block := func(worker string, min int) string {
		return land.ReadyNoteMarker + "\nBranch: b\nHead: h\nTarget: main\nWorker: " + worker + "\nSubmitted: " + at(min).Format(time.RFC3339) + "\n"
	}
	tests := []struct {
		name, notes string
		want        BeadFacts
		wantOK      bool
	}{
		{"two ready blocks give the first block's time", block("first", 4) + block("second", 9), BeadFacts{ID: "gt-x", Events: []Event{{Kind: "ready", Worker: "first", Submitted: at(4)}, {Kind: "ready", Worker: "second", Submitted: at(9)}}, FirstSubmitted: at(4), Landed: at(30)}, true},
		{"a rejection before the first block stays first", land.FormatRejectionNote(land.RejectionNote{Attempt: 1, Kind: "review", Reason: "om requested changes"}) + "\n" + block("rictus", 3), BeadFacts{ID: "gt-x", Events: []Event{{Kind: "reject", Attempt: 1, Class: "review"}, {Kind: "ready", Worker: "rictus", Submitted: at(3)}}, FirstSubmitted: at(3), Landed: at(30)}, true},
		{"notes with no ready block are not a landing", "a comment with no marker\n", BeadFacts{}, false},
		{"a ready block with no Submitted line has a zero FirstSubmitted", land.ReadyNoteMarker + "\nBranch: b\nHead: h\nTarget: main\nWorker: rictus\n", BeadFacts{ID: "gt-x", Events: []Event{{Kind: "ready", Worker: "rictus"}}, Landed: at(30)}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := FactsFor("gt-x", tt.notes, at(30))
			if ok != tt.wantOK || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("FactsFor(%q) = %+v, %v; want %+v, %v", tt.notes, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}
