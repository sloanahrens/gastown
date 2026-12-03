package polecat

import (
	"errors"
	"testing"
)

// TestAgentBeadRetireReadAgentBeadGoesToTheStore: ReadAgentBead is a plain
// store read — the known agent's bead and fields, two asks that both reach the
// store, and the store's error surfaced (gt-cc2cag).
func TestAgentBeadRetireReadAgentBeadGoesToTheStore(t *testing.T) {
	t.Parallel()
	mgr, _, db, _, _ := canonicalWithPolecats(t, true, "p1")
	id := mgr.agentBeadID("p1")

	before := db.readCount()
	issue, fields, err := mgr.ReadAgentBead(id)
	if err != nil {
		t.Fatalf("ReadAgentBead(%s): %v", id, err)
	}
	if issue == nil || issue.ID != id || fields == nil || fields.AgentState != "idle" {
		t.Fatalf("ReadAgentBead(%s) = %v, %+v, want the store's idle bead", id, issue, fields)
	}
	if _, _, err := mgr.ReadAgentBead(id); err != nil {
		t.Fatalf("second ReadAgentBead(%s): %v", id, err)
	}
	if got := db.readCount() - before; got != 2 {
		t.Errorf("two ReadAgentBead asks read the store %d times, want 2", got)
	}
	storeErr := errors.New("bd show: store unavailable")
	db.err = storeErr
	if _, _, err := mgr.ReadAgentBead(mgr.agentBeadID("ghost")); !errors.Is(err, storeErr) {
		t.Errorf("ReadAgentBead(unknown) err = %v, want the store's %v", err, storeErr)
	}
}
