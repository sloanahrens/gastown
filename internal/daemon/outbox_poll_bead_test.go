package daemon

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/session"
)

// TestOutboxPollBead: a record's own work bead answers without any read; a
// record that names none answers the intent record's slung bead, read for the
// record's rig and polecat; a failed read, and a record and read that both
// name no bead, are errors naming the seat.
func TestOutboxPollBead(t *testing.T) {
	t.Parallel()
	readErr := errors.New("store unreachable")
	for _, tc := range []struct {
		name     string
		workBead string
		read     func(rig, polecat string) (intent.Record, error)
		want     string
		wantErr  []string
	}{
		// The read fails, so only a path that does not call it can answer.
		{"record bead wins", "gt-record", func(string, string) (intent.Record, error) { return intent.Record{}, readErr }, "gt-record", nil},
		{"slung bead", "", func(rig, polecat string) (intent.Record, error) {
			if rig != "gastown" || polecat != "furiosa" {
				t.Errorf("read(%q, %q); want read(gastown, furiosa)", rig, polecat)
			}
			return intent.Record{SlungBead: "gt-slung"}, nil
		}, "gt-slung", nil},
		{"read error", "", func(string, string) (intent.Record, error) { return intent.Record{}, readErr }, "", []string{"gt-furiosa", "store unreachable"}},
		{"no bead", "", func(string, string) (intent.Record, error) { return intent.Record{}, nil }, "", []string{"names no bead", "gt-furiosa"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := outboxPollBead(session.SandboxRecord{Session: "gt-furiosa", Rig: "gastown", Polecat: "furiosa", WorkBead: tc.workBead}, tc.read)
			if len(tc.wantErr) == 0 {
				if err != nil || got != tc.want {
					t.Fatalf("outboxPollBead = %q, %v; want %q, nil", got, err, tc.want)
				}
				return
			}
			if err == nil || got != "" {
				t.Fatalf("outboxPollBead = %q, %v; want empty, error", got, err)
			}
			for _, want := range tc.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the error %q does not name %q", err, want)
				}
			}
		})
	}
}
