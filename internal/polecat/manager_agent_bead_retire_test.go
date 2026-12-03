package polecat

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/intent"
)

// TestAgentBeadRetireUnreadableSandboxFailsList: a seat whose record answers but
// whose sandbox record cannot be read fails the listing with an error naming the
// seat, and returns no listing. List used to skip the seat and return the rest
// (gt-bzxl8k).
func TestAgentBeadRetireUnreadableSandboxFailsList(t *testing.T) {
	t.Parallel()
	mgr, _, _, _, _ := canonicalWithPolecats(t, true, "toast")
	writeSeatRecord(t, mgr, "toast", intent.Record{TurnState: "done"})
	writeUnparseable(t, sandboxPath(mgr, "toast"))
	seat := intentSeat(mgr.rig.Name, "toast").String()
	polecats, err := mgr.List()
	if err == nil || !strings.Contains(err.Error(), seat) || !strings.Contains(err.Error(), "sandbox record") || polecats != nil {
		t.Fatalf("List() = %+v, %v, want no listing and an error naming seat %s and its sandbox record", polecats, err, seat)
	}
}

// TestAgentBeadRetireAgentBeadReadKeepsListing: a failed agent bead read is not a
// record read error, so the seat is still listed and List returns no error.
func TestAgentBeadRetireAgentBeadReadKeepsListing(t *testing.T) {
	t.Parallel()
	mgr, _, _, _, _ := canonicalWithPolecats(t, true, "toast")
	mgr.agentBD = agentReadFails{mgr.agentBD}
	writeSeatRecord(t, mgr, "toast", intent.Record{TurnState: "done"})
	polecats, err := mgr.List()
	if err != nil || len(polecats) != 1 || polecats[0].Name != "toast" {
		t.Fatalf("List() = %+v, %v, want the seat listed and no error", polecats, err)
	}
}

// TestAgentBeadRetireFirstSandboxErrorInSeatOrder: with two seats whose sandbox
// records cannot be read, the listing's error names the first seat in seat order.
func TestAgentBeadRetireFirstSandboxErrorInSeatOrder(t *testing.T) {
	t.Parallel()
	mgr, _, _, _, _ := canonicalWithPolecats(t, true, "alpha", "toast")
	for _, name := range []string{"alpha", "toast"} {
		writeSeatRecord(t, mgr, name, intent.Record{TurnState: "done"})
		writeUnparseable(t, sandboxPath(mgr, name))
	}
	seat := intentSeat(mgr.rig.Name, "alpha").String()
	polecats, err := mgr.List()
	if err == nil || !strings.Contains(err.Error(), seat) || polecats != nil {
		t.Fatalf("List() = %+v, %v, want no listing and an error naming the first seat %s", polecats, err, seat)
	}
}
