package cmd

import (
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/polecat"
)

const recordTestBeadID = "gt-gastown-polecat-toast"

// idlePreload is the preloaded agent bead the record tests judge: it reads idle
// and clean, the stale answer the seat's intent record must outrank.
func idlePreload() map[string]*beads.Issue {
	f := beads.AgentFields{AgentState: string(beads.AgentStateIdle), CleanupStatus: string(polecat.CleanupClean), RoleType: "polecat", Rig: "gastown"}
	return map[string]*beads.Issue{recordTestBeadID: {ID: recordTestBeadID, Description: beads.FormatAgentDescription("toast", &f)}}
}

// silentRecord answers the bead's own fields: the record a silent seat leaves,
// which keeps the preloaded bead's answer.
func silentRecord(_, _ string, beadFields *beads.AgentFields) (*beads.AgentFields, error) {
	return beadFields, nil
}

// TestPolecatBatchRecordRecord: a record that says working outranks a preloaded
// bead that reads idle. The reason names the record's state, which the
// read-error path (an empty status) does not produce, and the counter shows the
// read ran once with the preloaded fields.
func TestPolecatBatchRecordRecord(t *testing.T) {
	t.Parallel()
	calls := 0
	var passed *beads.AgentFields
	read := func(_, _ string, beadFields *beads.AgentFields) (*beads.AgentFields, error) {
		calls++
		passed = beadFields
		return &beads.AgentFields{AgentState: string(beads.AgentStateWorking)}, nil
	}
	status, ok := recoveryBatchShortcut(nil, idlePreload(), recordTestBeadID, "gastown", "toast", &polecat.Polecat{Name: "toast"}, read)
	if ok || status.Reason != "record-state-working" {
		t.Fatalf("shortcut returned ok = %v, reason = %q; want the record's working state named", ok, status.Reason)
	}
	if calls != 1 || passed == nil || passed.AgentState != string(beads.AgentStateIdle) {
		t.Fatalf("record read calls = %d, fields = %+v; want one call with the preloaded idle fields", calls, passed)
	}
}

// TestPolecatBatchRecordSilent: a silent record keeps the preloaded bead's
// answer, so an idle clean seat still takes the shortcut.
func TestPolecatBatchRecordSilent(t *testing.T) {
	t.Parallel()
	status, ok := recoveryBatchShortcut(nil, idlePreload(), recordTestBeadID, "gastown", "toast", &polecat.Polecat{Name: "toast"}, silentRecord)
	if !ok || status.Reason != "idle-from-agent-bead" {
		t.Fatalf("silent record: ok = %v, status = %+v; want the idle-from-agent-bead shortcut", ok, status)
	}
}

// TestPolecatBatchRecordUnreadable: a record that cannot be read is never a
// free seat, even when the failed read also answers idle fields; the shortcut
// hands it to the full check and names no state.
func TestPolecatBatchRecordUnreadable(t *testing.T) {
	t.Parallel()
	read := func(_, _ string, _ *beads.AgentFields) (*beads.AgentFields, error) {
		return &beads.AgentFields{AgentState: string(beads.AgentStateIdle), CleanupStatus: string(polecat.CleanupClean)}, errors.New("record unreadable")
	}
	status, ok := recoveryBatchShortcut(nil, idlePreload(), recordTestBeadID, "gastown", "toast", &polecat.Polecat{Name: "toast"}, read)
	if ok || status.Reason != "" {
		t.Fatalf("unreadable record: ok = %v, reason = %q; want the full check with no state named", ok, status.Reason)
	}
}

// TestPolecatBatchRecordNoBead: a seat with no preloaded agent bead never has
// its record read, so a record cannot clear a seat whose bead was absent.
func TestPolecatBatchRecordNoBead(t *testing.T) {
	t.Parallel()
	calls := 0
	read := func(_, _ string, _ *beads.AgentFields) (*beads.AgentFields, error) {
		calls++
		return &beads.AgentFields{AgentState: string(beads.AgentStateIdle), CleanupStatus: string(polecat.CleanupClean)}, nil
	}
	if status, ok := recoveryBatchShortcut(nil, nil, recordTestBeadID, "gastown", "toast", &polecat.Polecat{Name: "toast"}, read); ok {
		t.Fatalf("shortcut cleared a seat whose agent bead was not preloaded (status %+v)", status)
	}
	if calls != 0 {
		t.Fatalf("record read calls = %d for a seat with no preloaded bead, want 0", calls)
	}
}

// TestPolecatBatchRecordKeepsBeadGuards: a record that says idle and clean does
// not clear a seat whose preloaded bead still shows an open merge request, a
// failed push or a failed merge request; the record carries none of those.
func TestPolecatBatchRecordKeepsBeadGuards(t *testing.T) {
	t.Parallel()
	idleClean := func(_, _ string, _ *beads.AgentFields) (*beads.AgentFields, error) {
		return &beads.AgentFields{AgentState: string(beads.AgentStateIdle), CleanupStatus: string(polecat.CleanupClean)}, nil
	}
	for name, guard := range map[string]beads.AgentFields{
		"open merge request": {ActiveMR: "gt-mr-1"},
		"failed push":        {PushFailed: true},
		"failed merge":       {MRFailed: true},
	} {
		f := guard
		f.AgentState, f.CleanupStatus, f.RoleType, f.Rig = string(beads.AgentStateIdle), string(polecat.CleanupClean), "polecat", "gastown"
		preload := map[string]*beads.Issue{recordTestBeadID: {ID: recordTestBeadID, Description: beads.FormatAgentDescription("toast", &f)}}
		if status, ok := recoveryBatchShortcut(nil, preload, recordTestBeadID, "gastown", "toast", &polecat.Polecat{Name: "toast"}, idleClean); ok {
			t.Errorf("%s: an idle clean record cleared the seat (status %+v)", name, status)
		}
	}
}
