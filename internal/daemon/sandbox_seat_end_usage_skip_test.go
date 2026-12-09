package daemon

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/usageattrib"
)

// TestSeatEndUsageSkipLeavesAWrittenRecord: a work record already on disk is
// left alone, a missing one is written, and an unreadable one is logged and
// written again (gt-2a2m56).
func TestSeatEndUsageSkipLeavesAWrittenRecord(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		onDisk     string // "record" reads, "directory" is the read error, "" is none.
		wantWrites int
		wantLog    string
	}{
		{"a record already on disk is left alone", "record", 0, "its usage record is already written"},
		{"no record is written as before", "", 1, "wrote its usage record"},
		{"a record that cannot be read is written again, naming the bead", "directory", 1, "its usage record for bead " + endBead + " cannot be read"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			f.seedAgent()
			f.retire(intent.DesiredStop)
			f.writeSeatRecordAt(start)
			usageDir := filepath.Join(constants.TownRuntimePath(f.town), "usage")
			switch tt.onDisk {
			case "record":
				if err := usageattrib.Write(usageDir, usageRunRecord(endBead, "s-1", start, start.Add(2*time.Hour), 100), []string{"s-1"}); err != nil {
					t.Fatalf("staging the record: %v", err)
				}
			case "directory":
				if err := os.MkdirAll(usageattrib.WorkRecordPath(usageDir, endBead), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			transcript := filepath.Join(f.town, "transcripts", "new-session.jsonl")
			writeUsageTranscript(t, transcript, start.Add(time.Hour), seatCallLine("new", 100, 50, 20))
			f.host.seatUsage.list = func(_, _ string) ([]string, error) { return []string{transcript}, nil }
			var writes int
			f.host.seatUsage.write = func(string, dashboard.UsageRecord, []string) error { writes++; return nil }
			logs := &strings.Builder{}
			f.host.d.logger = log.New(logs, "", 0)

			if !f.host.endFinishedSandboxSeat(endRig, endPolecat, sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}) {
				t.Fatal("the finished seat was not removed")
			}
			if writes != tt.wantWrites || !strings.Contains(logs.String(), tt.wantLog) {
				t.Errorf("writes = %d, log = %q; want %d writes and a log naming %q", writes, logs.String(), tt.wantWrites, tt.wantLog)
			}
		})
	}
}
