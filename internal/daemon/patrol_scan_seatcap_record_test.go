package daemon

import (
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// seatCapRecordTown is a town where both seats are closed (cap 0), so the seat
// key seatCap names is the agent it read.
func seatCapRecordTown(t *testing.T) string {
	t.Helper()
	town := t.TempDir()
	writeTownFile(t, town, "settings/config.json", `{"type":"town-settings","version":1,"polecat_pool":{"seats":{"record-agent":{"cap":0},"bead-agent":{"cap":0}}}}`)
	return town
}

// seatCapRecordCase runs seatCap("gastown", "ruby") in town. record is the
// intent-record read, nil to read the record on disk under town. want is the
// cap seatCap answers; readErr, when set, is the record read's error instead of
// a seat.
func seatCapRecordCase(t *testing.T, town string, record func(intent.Seat) (seatfacts.Facts, error), want patrolscan.SeatCap, readErr error) {
	t.Helper()
	clk := newFixedClock()
	h := &patrolScanHost{
		d: &Daemon{config: &Config{TownRoot: town}, tmux: newFakeTmux(clk), clock: clk},
	}
	if record != nil {
		h.seatFacts = func(_ string, s intent.Seat) (seatfacts.Facts, error) { return record(s) }
	}
	got, err := h.seatCap("gastown", "ruby")
	if readErr != nil {
		if !errors.Is(err, readErr) {
			t.Fatalf("seatCap error = %v, want the record read's %v", err, readErr)
		}
		if got != (patrolscan.SeatCap{}) {
			t.Fatalf("seatCap = %+v, want the zero cap: an unreadable record is no cap", got)
		}
		return
	}
	if err != nil {
		t.Fatalf("seatCap: %v", err)
	}
	if got != want {
		t.Fatalf("seatCap = %+v, want %+v", got, want)
	}
}

func TestPatrolSeatCapRecordRecord(t *testing.T) {
	t.Parallel()
	seatCapRecordCase(t, seatCapRecordTown(t),
		func(intent.Seat) (seatfacts.Facts, error) { return seatfacts.Facts{Agent: "record-agent"}, nil },
		patrolscan.SeatCap{Closed: true, Key: "polecat_pool.seats.record-agent.cap"}, nil)
}

// The record here is the production read's, from a file on disk that names no
// agent: with several seats the restart answers to none, so no seat cap holds
// it. The seat record is the source; nothing falls back to an agent bead.
func TestPatrolSeatCapRecordSilent(t *testing.T) {
	t.Parallel()
	town := seatCapRecordTown(t)
	writeJSONFile(t, intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ruby"}.Path(town), intent.Record{WorkBead: "gt-work"})
	seatCapRecordCase(t, town, nil, patrolscan.SeatCap{}, nil)
}

func TestPatrolSeatCapRecordUnreadable(t *testing.T) {
	t.Parallel()
	readErr := errors.New("the record is not a record")
	seatCapRecordCase(t, seatCapRecordTown(t),
		func(intent.Seat) (seatfacts.Facts, error) { return seatfacts.Facts{Held: true}, readErr }, patrolscan.SeatCap{}, readErr)
}

// TestAgentBeadRetireRecordedAgentRecordOnly: recordedAgent reads the intent
// record alone. A record that names no agent answers "" and an unreadable
// record is an error; the agent bead is never consulted, even when one exists
// and names an agent (agent bead retirement, 2026-12-01 ruling).
func TestAgentBeadRetireRecordedAgentRecordOnly(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	db := beadsfake.New()
	id := beads.AgentBeadIDFor(constants.RolePolecat, "gastown", "ruby", town)
	if id == "" {
		t.Fatal("the town gives gastown/ruby no agent bead id")
	}
	if _, err := db.Create(beads.CreateOptions{
		ID: id, Title: id, Labels: []string{"gt:agent"}, Priority: -1,
		Description: beads.FormatAgentDescription(id, &beads.AgentFields{
			RoleType: constants.RolePolecat, Rig: "gastown", Agent: "bead-agent",
		}),
	}); err != nil {
		t.Fatal(err)
	}
	// The bead names an agent, so the silent-record case is red against the
	// old agent-bead fallback: that path would answer "bead-agent".
	h := &patrolScanHost{
		d:                 &Daemon{config: &Config{TownRoot: town}},
		openRecoveryBeads: func([]string) beads.Client { return db },
		seatFacts:         func(string, intent.Seat) (seatfacts.Facts, error) { return seatfacts.Facts{}, nil },
	}
	if agent, err := h.recordedAgent("gastown", "ruby"); err != nil || agent != "" {
		t.Fatalf("recordedAgent of a silent record = %q, %v; want \"\" and no error: the record is the only source", agent, err)
	}

	readErr := errors.New("record unreadable")
	h.seatFacts = func(string, intent.Seat) (seatfacts.Facts, error) { return seatfacts.Facts{}, readErr }
	if agent, err := h.recordedAgent("gastown", "ruby"); !errors.Is(err, readErr) || agent != "" {
		t.Fatalf("recordedAgent of an unreadable record = %q, %v; want \"\" and the record's error", agent, err)
	}
}

// The census counts a live polecat on the agent its intent record names, not
// the agent bead's, through seatLiveAgent.
func TestPatrolSeatCapRecordCensus(t *testing.T) {
	t.Parallel()
	settings := seatMapSettings(threeSeats)
	h, _ := seatLiveHost(t, settings, []sessionEnv{{rig: "gastown", name: "ruby", agent: "claude-haiku"}}, noAgentRecord)
	h.seatFacts = func(string, intent.Seat) (seatfacts.Facts, error) {
		return seatfacts.Facts{Agent: "claude-sonnet"}, nil
	}

	byAgent, total, err := h.livePolecatCensus("", seatLivePool(t, settings))
	if err != nil {
		t.Fatalf("livePolecatCensus: %v", err)
	}
	if total != 1 || byAgent["claude-sonnet"] != 1 || byAgent["claude-haiku"] != 0 {
		t.Fatalf("census = %v (total %d), want the one polecat on the record's claude-sonnet", byAgent, total)
	}
}

// The reap tells a sandbox seat from a host seat by the agent its intent
// record names, not the agent bead's, through openshellSeat.
func TestPatrolSeatCapRecordReap(t *testing.T) {
	t.Parallel()
	h := reapHost(t, enabledCleanup("gastown"), nil, nil)
	writeTownFile(t, h.town(), "settings/config.json", endSettings)
	h.seatFacts = func(string, intent.Seat) (seatfacts.Facts, error) { return seatfacts.Facts{Agent: endSandboxIn}, nil }

	got, err := h.SandboxSeat("gastown", "agate")
	if err != nil {
		t.Fatalf("SandboxSeat: %v", err)
	}
	if !got {
		t.Fatal("SandboxSeat = false, want the record's openshell agent read as a sandbox seat")
	}
}
