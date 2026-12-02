package landworker

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
)

// seatLanding runs one pass for opal, whose seat record is written with agent.
// Opal's agent bead names claude-haiku, the agent the retired fallback read, so
// a landing that records it read the bead. read replaces the worker's seat
// record read; nil reads the record the town holds.
func seatLanding(t *testing.T, agent string, read func(string) (string, error)) (string, []string) {
	t.Helper()
	town := t.TempDir()
	if _, err := intent.Update(town, intent.Seat{Rig: "gastown", Role: "polecat", Name: "opal"},
		func(r *intent.Record) error { r.Agent = agent; return nil }); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.bd.Seed(beads.Issue{ID: beads.PolecatBeadID("gastown", "opal"), Title: "opal", Status: "done", Type: "agent",
		Description: "role_type: polecat\nrig: gastown\nagent_state: done\nhook_bead: null\nagent: claude-haiku"})
	if read == nil {
		read = SeatAgentRecordReader(town, "gastown")
	}
	h.w.SeatAgentRecord = read
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	if rep := h.w.Pass(context.Background()); rep.Landed != 1 {
		t.Fatalf("report %v; want one landing", rep)
	}
	return h.lander.calls[0].Agent, logs
}

// TestAgentBeadRetireSeatAgentBlank: a seat record naming no agent records no
// agent, and the agent bead the seat wrote is not read in its place (gt-7ksq7i).
func TestAgentBeadRetireSeatAgentBlank(t *testing.T) {
	t.Parallel()
	if got, _ := seatLanding(t, "", nil); got != "" {
		t.Errorf("landing agent = %q, want none for a blank seat record", got)
	}
}

// TestAgentBeadRetireSeatAgentRecord: a seat record that names an agent is
// recorded, and an unreadable record is logged and records no agent (gt-7ksq7i).
func TestAgentBeadRetireSeatAgentRecord(t *testing.T) {
	t.Parallel()
	failed := func(string) (string, error) { return "", fmt.Errorf("unreadable record") }
	cases := []struct {
		name    string
		agent   string
		read    func(string) (string, error)
		want    string
		wantLog bool
	}{
		{name: "record answers", agent: "claude-opus", want: "claude-opus"},
		{name: "record unreadable", agent: "claude-opus", read: failed, want: "", wantLog: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, logs := seatLanding(t, tc.agent, tc.read)
			if got != tc.want {
				t.Errorf("landing agent = %q, want %q", got, tc.want)
			}
			if all := strings.Join(logs, "\n"); tc.wantLog && (!strings.Contains(all, "seat record") || !strings.Contains(all, "opal")) {
				t.Errorf("logs %q; want the unreadable record named for opal", logs)
			}
		})
	}
}
