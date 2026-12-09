package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/session"
)

// seedSandboxRecordSeat writes the sandbox record naming workBead, the record
// sandboxSeatsOfBead reads a bead's seats from (gt-bf8bb2).
func seedSandboxRecordSeat(t *testing.T, town, name, workBead, branch string) {
	t.Helper()
	if err := session.WriteSandboxRecord(town, session.SandboxRecord{
		Session: session.PolecatSessionName(session.DefaultPrefix, name),
		Rig:     endRig, Polecat: name, Gateway: "gw1", Branch: branch, WorkBead: workBead,
	}); err != nil {
		t.Fatal(err)
	}
}

// TestTakeoverSeatEndOffersTheSandboxRecordSeats: a seat a takeover's bead names
// only through its sandbox record is offered the end with its own branch, once
// with the block's branch when both name it. A registry that cannot be listed
// says so and still offers the bead's seats; a bead and registry that name no
// seat end nothing and keep the no-seat line (gt-bf8bb2).
func TestTakeoverSeatEndOffersTheSandboxRecordSeats(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef"
	const crew = "crew/overseer/" + endBead
	const ace = "polecat/ace/" + endBead
	ready := func(branch string) string {
		return land.FormatReadyNote(land.Work{Branch: branch, Head: head, Target: "main", Worker: "town/crew/overseer"})
	}
	const (
		noSeed = iota
		agentAndRecord
		recordOnly
	)
	tests := []struct {
		name         string
		notes        string
		breakRecords bool
		seed         int
		wantName     string
		wantBranch   string
		wantLogs     []string
	}{
		{"a record names the seat the bead does not", ready(crew), false, agentAndRecord, "ace", ace + "+x1", nil},
		{"a block and a record name one seat, offered with the block's branch", ready(ace), false, recordOnly, "ace", ace, nil},
		{"a failed listing still offers the bead's own seat", ready(ace), true, noSeed, "ace", ace, []string{"sandbox records not read"}},
		{"no seat in the bead or the records offers nothing", ready(crew), false, noSeed, "", "", []string{"name no polecat seat"}},
		{"a failed listing over a bead with no seat says no seat", ready(crew), true, noSeed, "", "", []string{"sandbox records not read", "name no polecat seat"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var logs strings.Builder
			d, got, agents := seatEndCalls(t, &beads.Issue{ID: endBead, Assignee: "town/crew/overseer", Notes: tt.notes}, &logs)
			if tt.breakRecords {
				dir := session.SandboxRegistryDir(d.config.TownRoot)
				if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(dir, []byte("x\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			switch tt.seed {
			case agentAndRecord:
				seedSeatAgent(t, d, agents, "ace", beads.AgentFields{HookBead: endBead, Branch: ace + "+x1"})
				seedSandboxRecordSeat(t, d.config.TownRoot, "ace", endBead, ace+"+x1")
			case recordOnly:
				seedSandboxRecordSeat(t, d.config.TownRoot, "ace", endBead, ace+"+x1")
			}
			d.runSandboxSeatEnd(endRig, landingRecord(t, head, crew),
				land.Work{BeadID: endBead, Head: head, Branch: crew, Worker: "town/crew/overseer"})
			if tt.wantName == "" {
				if len(*got) != 0 {
					t.Fatalf("seat ends offered = %+v, want none", *got)
				}
			} else if len(*got) != 1 || (*got)[0].name != tt.wantName || (*got)[0].landing.Branch != tt.wantBranch {
				t.Fatalf("seat ends offered = %+v, want %s on %q", *got, tt.wantName, tt.wantBranch)
			}
			for _, want := range tt.wantLogs {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("log = %q, want it to name %q", logs.String(), want)
				}
			}
		})
	}
}
