package daemon

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/intent"
)

// TestRecordEscalationStop: a file-mode seat that escalates above LOW writes
// no turn end, so the stop must reach its intent record or the seat reads as working.
func TestRecordEscalationStop(t *testing.T) {
	t.Parallel()
	const rig, name, bead = "gastown", "furiosa", "gt-6ipsl6"
	now := time.Date(2026, 12, 4, 6, 0, 0, 0, time.UTC)
	slung := func(b string) *intent.Record { return &intent.Record{SlungBead: b, SlungAt: now.Add(-time.Hour)} }
	tests := []struct {
		name      string
		record    any    // written as the seat's record file
		blockLock bool   // a regular file where the intent lock dir goes
		wantErr   string // substring of the error naming the failed step
		wantStop  bool   // the record must now read stuck/ESCALATED on bead
	}{
		{name: "slung bead without turn state records the stop", record: slung(bead), wantStop: true},
		{name: "turn state already recorded is left as it is", record: &intent.Record{SlungBead: bead, SlungAt: now.Add(-time.Hour), TurnState: string(beads.AgentStateDone), ExitType: done.ExitCompleted}},
		{name: "no slung bead is left as it is", record: &intent.Record{SlungAt: now.Add(-time.Hour)}},
		{name: "another slung bead is left as it is", record: slung("gt-other")},
		{name: "unreadable record is an error naming the read", record: "not a record", wantErr: "read the intent record"},
		{name: "record that cannot be written is an error naming the write", record: slung(bead), blockLock: true, wantErr: "record the escalation stop"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			h := &patrolScanHost{d: &Daemon{config: &Config{TownRoot: town}}}
			seat := intent.Seat{Rig: rig, Role: constants.RolePolecat, Name: name}
			path := seat.Path(town)
			writeJSONFile(t, path, tc.record)
			if tc.blockLock {
				writeJSONFile(t, filepath.Join(town, ".runtime", "locks", "intent", rig), "not a directory")
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			err = h.recordEscalationStop(rig, name, bead, now)
			if (err == nil) != (tc.wantErr == "") || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("recordEscalationStop: error %v, want one containing %q", err, tc.wantErr)
			}
			if tc.wantStop {
				rec, err := intent.Read(town, seat)
				if err != nil {
					t.Fatalf("read back the record: %v", err)
				}
				if rec.TurnState != string(beads.AgentStateStuck) || rec.ExitType != done.ExitEscalated || rec.LastWorkBead != bead || rec.CleanupStatus != "" {
					t.Errorf("turn state %q, exit %q, last work bead %q, cleanup %q; want stuck, ESCALATED, %q, empty",
						rec.TurnState, rec.ExitType, rec.LastWorkBead, rec.CleanupStatus, bead)
				}
				return
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Errorf("record changed on a refused or failed stop:\nbefore %s\nafter  %s", before, after)
			}
		})
	}
}
