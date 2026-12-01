package polecat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/session"
)

const seatFieldsSeat = "toast"

// seatFieldsManager is a manager over a town under t.TempDir(), whose bead
// store has no database: only the record a test writes answers.
func seatFieldsManager(t *testing.T) *Manager {
	t.Helper()
	return newTestManager(&rig.Rig{Name: "rig", Path: filepath.Join(t.TempDir(), "rig")}, nil, nil, newNoDatabaseDB())
}

// writeUnparseable writes JSON no record parses at path, creating its directory.
func writeUnparseable(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func sandboxPath(m *Manager, name string) string {
	return filepath.Join(session.SandboxRegistryDir(m.townRoot), m.sessionName(name)+".json")
}

// TestManagerSeatFieldsRecord: a written record answers its fields and its sandbox branch.
func TestManagerSeatFieldsRecord(t *testing.T) {
	t.Parallel()
	m := seatFieldsManager(t)
	writeSeatRecord(t, m, seatFieldsSeat, intent.Record{TurnState: "done", ExitType: "COMPLETED", CleanupStatus: "clean", WorkBead: "gt-hook", LastWorkBead: "gt-last", Agent: "claude-sonnet"})
	sandbox := session.SandboxRecord{Session: m.sessionName(seatFieldsSeat), Rig: m.rig.Name, Polecat: seatFieldsSeat, Branch: "polecat/toast/gt-hook"}
	if err := session.WriteSandboxRecord(m.townRoot, sandbox); err != nil {
		t.Fatalf("writing the sandbox record: %v", err)
	}
	got, err := m.SeatFields(seatFieldsSeat, &beads.AgentFields{AgentState: "stuck", HookBead: "gt-bead", Branch: "bead-branch"})
	want := &beads.AgentFields{AgentState: "done", HookBead: "gt-hook", ExitType: "COMPLETED", CleanupStatus: "clean", Agent: "claude-sonnet", LastSourceIssue: "gt-last", Branch: sandbox.Branch}
	if err != nil || got == nil || *got != *want {
		t.Fatalf("SeatFields() = %+v, %v, want %+v and no error", got, err, want)
	}
}

// TestManagerSeatFieldsSilent: a record that answers nothing returns the bead's
// fields unchanged, nil included, and never reads the sandbox record.
func TestManagerSeatFieldsSilent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		bead *beads.AgentFields
	}{{"the bead's fields unchanged", &beads.AgentFields{AgentState: "stuck", HookBead: "gt-hook", Branch: "bead-branch"}}, {"nil bead fields stay nil", nil}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := seatFieldsManager(t)
			writeSeatRecord(t, m, seatFieldsSeat, intent.Record{LastWorkBead: "gt-last"})
			writeUnparseable(t, sandboxPath(m, seatFieldsSeat)) // would fail if read
			got, err := m.SeatFields(seatFieldsSeat, tc.bead)
			if err != nil || got != tc.bead {
				t.Fatalf("SeatFields() = %+v, %v, want the bead's own %+v and no error", got, err, tc.bead)
			}
		})
	}
}

// TestManagerSeatFieldsRefused: an unreadable intent record and an unreadable
// sandbox record each answer no fields and an error naming the seat.
func TestManagerSeatFieldsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		sandbox bool
	}{{"an unreadable intent record", false}, {"an unreadable sandbox record", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := seatFieldsManager(t)
			seat := intentSeat(m.rig.Name, seatFieldsSeat).String()
			if tc.sandbox {
				writeSeatRecord(t, m, seatFieldsSeat, intent.Record{TurnState: "done"})
				writeUnparseable(t, sandboxPath(m, seatFieldsSeat))
			} else {
				writeUnparseable(t, intentSeat(m.rig.Name, seatFieldsSeat).Path(m.townRoot))
			}
			got, err := m.SeatFields(seatFieldsSeat, &beads.AgentFields{AgentState: "working", HookBead: "gt-bead"})
			if got != nil {
				t.Errorf("SeatFields() = %+v, want nil fields", got)
			}
			if err == nil || !strings.Contains(err.Error(), seat) {
				t.Fatalf("SeatFields() error = %v, want an error naming seat %s", err, seat)
			}
		})
	}
}
