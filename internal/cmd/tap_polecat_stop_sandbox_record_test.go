package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/stretchr/testify/require"
)

// TestSandboxStopRecordFinished: a finished, clean seat recorded only in its
// intent record is ended, though the record names its submitted work bead.
func TestSandboxStopRecordFinished(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ state, exit, work string }{
		{state: "done", work: "gt-landed"},
		{state: "stuck", exit: "DEFERRED", work: "gt-resume"},
	} {
		town := t.TempDir()
		_, err := intent.Update(town, intent.Seat{Rig: "gastown", Role: "polecat", Name: "ember"}, func(r *intent.Record) error {
			r.TurnState, r.ExitType, r.CleanupStatus, r.WorkBead = tc.state, tc.exit, "clean", tc.work
			return nil
		})
		require.NoError(t, err)
		if fields, err := seatFieldsFromRecord(town, "gastown", "ember", nil, errors.New("agent bead unreadable")); err != nil || sandboxPolecatNotFinished(fields) != "" {
			t.Fatalf("%s record: %+v, %v, want the finished seat to end", tc.state, fields, err)
		}
	}
}

// TestSandboxStopRecordRefused: a working record, an unreadable record and a
// record whose sandbox read fails each leave the session, though the agent bead
// says done and clean.
func TestSandboxStopRecordRefused(t *testing.T) {
	t.Parallel()
	clean := &beads.AgentFields{AgentState: "done", CleanupStatus: "clean", ExitType: "COMPLETED"}
	seat := intent.Seat{Rig: "gastown", Role: "polecat", Name: "ember"}
	working, unreadable, badSandbox := t.TempDir(), t.TempDir(), t.TempDir()
	_, err := intent.Update(working, seat, func(r *intent.Record) error {
		r.TurnState, r.WorkBead = "working", "gt-current"
		return nil
	})
	require.NoError(t, err)
	_, err = intent.Update(badSandbox, seat, func(r *intent.Record) error {
		r.TurnState, r.ExitType, r.CleanupStatus, r.WorkBead = "done", "COMPLETED", "clean", "gt-landed"
		return nil
	})
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(seat.Path(unreadable), 0o755))
	sandbox := filepath.Join(session.SandboxRegistryDir(badSandbox), polecatSessionNameIn("gastown", "ember")+".json")
	require.NoError(t, os.MkdirAll(filepath.Dir(sandbox), 0o755))
	require.NoError(t, os.WriteFile(sandbox, []byte("{"), 0o644))
	for _, tc := range []struct{ name, town string }{
		{name: "working", town: working},
		{name: "unreadable record", town: unreadable},
		{name: "unreadable sandbox record", town: badSandbox},
	} {
		if fields, err := seatFieldsFromRecord(tc.town, "gastown", "ember", clean, nil); err == nil && sandboxPolecatNotFinished(fields) == "" {
			t.Fatalf("%s was allowed to end over a clean agent bead", tc.name)
		}
	}
}

// TestSandboxStopRecordSilent: a record answering nothing leaves the agent bead
// to decide, its fields and its read error both.
func TestSandboxStopRecordSilent(t *testing.T) {
	t.Parallel()
	if fields, err := seatFieldsFromRecord(t.TempDir(), "gastown", "ember", &beads.AgentFields{AgentState: "done", CleanupStatus: "clean", ExitType: "COMPLETED"}, nil); err != nil || sandboxPolecatNotFinished(fields) != "" {
		t.Fatalf("a silent record with a clean bead was not ended: %+v, %v", fields, err)
	}
	if fields, err := seatFieldsFromRecord(t.TempDir(), "gastown", "ember", &beads.AgentFields{AgentState: "done", CleanupStatus: "clean", ExitType: "COMPLETED", HookBead: "gt-x"}, nil); err != nil || sandboxPolecatNotFinished(fields) == "" {
		t.Fatalf("a silent record with a hooked bead was not left: %+v, %v", fields, err)
	}
	if fields, err := seatFieldsFromRecord(t.TempDir(), "gastown", "ember", nil, errors.New("dolt unreachable")); err == nil {
		t.Fatalf("a silent record dropped the agent bead's read error and answered %+v", fields)
	}
}
