package landworker

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
)

// seatLanding runs one pass for opal, whose seat record names agent and whose
// agent bead names beadAgent; read and beadID replace the worker's two reads.
func seatLanding(t *testing.T, agent, beadAgent string, read func(string) (string, error), beadID func(string) string) (string, []string) {
	t.Helper()
	town := t.TempDir()
	if _, err := intent.Update(town, intent.Seat{Rig: "gastown", Role: "polecat", Name: "opal"},
		func(r *intent.Record) error { r.Agent = agent; return nil }); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.bd.Seed(beads.Issue{ID: beads.PolecatBeadID("gastown", "opal"), Title: "opal", Status: "done", Type: "agent",
		Description: "role_type: polecat\nrig: gastown\nagent_state: done\nhook_bead: null\nagent: " + beadAgent})
	if read == nil {
		read = SeatAgentRecordReader(town, "gastown")
	}
	h.w.SeatAgentRecord = read
	h.w.AgentBeadID = beadID
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	if rep := h.w.Pass(context.Background()); rep.Landed != 1 {
		t.Fatalf("report %v; want one landing", rep)
	}
	return h.lander.calls[0].Agent, logs
}

// A landing records the agent the seat record names and reads no agent bead (gt-gznkza).
func TestSeatAgentRecordUsed(t *testing.T) {
	t.Parallel()
	noRead := func(string) string { t.Error("read the agent bead of a seat the record answered"); return "" }
	if got, _ := seatLanding(t, "claude-opus", "claude-haiku", nil, noRead); got != "claude-opus" {
		t.Errorf("landing agent = %q, want the record's claude-opus", got)
	}
}

// A seat record naming no agent keeps the agent bead's answer (gt-gznkza).
func TestSeatAgentRecordSilent(t *testing.T) {
	t.Parallel()
	beadID := func(polecat string) string { return beads.PolecatBeadID("gastown", polecat) }
	if got, _ := seatLanding(t, "", "claude-haiku", nil, beadID); got != "claude-haiku" {
		t.Errorf("landing agent = %q, want the agent bead's claude-haiku", got)
	}
}

// An unreadable record is logged and records no agent, and the bead is not read in its place (gt-gznkza).
func TestSeatAgentRecordError(t *testing.T) {
	t.Parallel()
	noRead := func(string) string { t.Error("read the agent bead of a seat its record is unreadable for"); return "" }
	failed := func(string) (string, error) { return "", fmt.Errorf("unreadable record") }
	got, logs := seatLanding(t, "", "claude-haiku", failed, noRead)
	if got != "" {
		t.Errorf("landing agent = %q, want none for an unreadable record", got)
	}
	if all := strings.Join(logs, "\n"); !strings.Contains(all, "seat record") || !strings.Contains(all, "opal") {
		t.Errorf("logs %q; want the unreadable record named for opal", logs)
	}
}
