package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/intent"
)

var clearSeat = intent.Seat{Rig: "myr", Role: constants.RolePolecat, Name: "mycat"}
var clearEnded = time.Date(2026, 11, 29, 13, 5, 0, 0, time.UTC)

// legacyAgentDescription renders the key: value lines the retired agent-bead
// formatter wrote, so a test can still seed the agent bead its fixture needs:
// the production AgentRecord fallback parses these lines from the description.
func legacyAgentDescription(f beads.AgentFields) string {
	lines := []string{"role_type: " + f.RoleType, "agent_state: " + f.AgentState}
	if f.Rig != "" {
		lines = append(lines, "rig: "+f.Rig)
	}
	if f.HookBead != "" {
		lines = append(lines, "hook_bead: "+f.HookBead)
	}
	if f.CleanupStatus != "" {
		lines = append(lines, "cleanup_status: "+f.CleanupStatus)
	}
	if f.Agent != "" {
		lines = append(lines, "agent: "+f.Agent)
	}
	if f.Branch != "" {
		lines = append(lines, "branch: "+f.Branch)
	}
	if f.ExitType != "" {
		lines = append(lines, "exit_type: "+f.ExitType)
	}
	if f.LastSourceIssue != "" {
		lines = append(lines, "last_source_issue: "+f.LastSourceIssue)
	}
	return strings.Join(lines, "\n")
}

// clearTown files the seat's agent bead and returns a host, its fake, the town and the bead id.
func clearTown(t *testing.T, state, exit string) (*patrolScanHost, *beadsfake.Fake, string, string) {
	t.Helper()
	town, db := t.TempDir(), beadsfake.New()
	id := beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(town, "myr"), "myr", "mycat")
	db.Seed(beads.Issue{ID: id, Description: legacyAgentDescription(beads.AgentFields{RoleType: constants.RolePolecat, Rig: "myr", AgentState: state, ExitType: exit})})
	return &patrolScanHost{d: &Daemon{config: &Config{TownRoot: town}}, openRecoveryBeads: func([]string) beads.Client { return db }}, db, town, id
}

// beadCallCounter wraps an agent-bead store and counts calls to four of the
// client's methods: Show, ShowMultiple, List and Update. It counts four, not
// every method of beads.Client: a call through any other method passes through
// without incrementing calls, so a zero count proves these four were not called,
// not that no agent-bead method was. agentCalls counts only agentID's Shows.
type beadCallCounter struct {
	beads.Client
	calls      int
	agentID    string
	agentCalls int
}

func (c *beadCallCounter) Show(id string) (*beads.Issue, error) {
	c.calls++
	if id == c.agentID {
		c.agentCalls++
	}
	return c.Client.Show(id)
}

func (c *beadCallCounter) ShowMultiple(ids []string) (map[string]*beads.Issue, error) {
	c.calls++
	return c.Client.ShowMultiple(ids)
}

func (c *beadCallCounter) List(opts beads.ListOptions) ([]*beads.Issue, error) {
	c.calls++
	return c.Client.List(opts)
}

func (c *beadCallCounter) Update(id string, opts beads.UpdateOptions) error {
	c.calls++
	return c.Client.Update(id, opts)
}

// countBeadCalls routes the host's agent-bead store through a counter.
func countBeadCalls(h *patrolScanHost, db *beadsfake.Fake) *beadCallCounter {
	c := &beadCallCounter{Client: db}
	h.openRecoveryBeads = func([]string) beads.Client { return c }
	return c
}

// seedTurn writes the seat's record with a turn that ended at clearEnded.
func seedTurn(t *testing.T, town, turnState, exit string) {
	t.Helper()
	seedTurnName(t, town, clearSeat.Name, turnState, exit)
}

// seedTurnName writes the named seat's record with a turn that ended at clearEnded.
func seedTurnName(t *testing.T, town, name, turnState, exit string) {
	t.Helper()
	if _, err := intent.Update(town, intent.Seat{Rig: "myr", Role: constants.RolePolecat, Name: name}, func(r *intent.Record) error {
		*r = intent.Record{SlungBead: "gt-work", SlungAt: clearEnded.Add(-time.Minute), TurnState: turnState, ExitType: exit, CleanupStatus: "dirty", LastWorkBead: "gt-work", TurnEndedAt: clearEnded}
		return nil
	}); err != nil {
		t.Fatalf("seed the record: %v", err)
	}
}

func wantBead(t *testing.T, db *beadsfake.Fake, id, state, exit string) {
	t.Helper()
	is, err := db.Show(id)
	if err != nil {
		t.Fatalf("show the agent bead: %v", err)
	}
	desc := is.Description
	if !strings.Contains(desc, "agent_state: "+state) ||
		(exit == "" && strings.Contains(desc, "exit_type:")) ||
		(exit != "" && !strings.Contains(desc, "exit_type: "+exit)) {
		t.Fatalf("agent bead description = %q; want state %q exit %q", desc, state, exit)
	}
}

func wantRecord(t *testing.T, town, state, exit string) {
	t.Helper()
	rec, err := intent.Read(town, clearSeat)
	if err != nil || rec.TurnState != state || rec.ExitType != exit {
		t.Fatalf("record = %+v (read error %v); want turn %q exit %q", rec, err, state, exit)
	}
}

func wantNoBeadCalls(t *testing.T, c *beadCallCounter) {
	t.Helper()
	if c.calls != 0 {
		t.Fatalf("agent-bead calls = %d; want none", c.calls)
	}
}

// TestAgentBeadRetireClearStuckExit: a record that reads stuck with the wanted
// exit clears with no agent-bead call at all, and the bead keeps reading stuck
// whatever it says.
func TestAgentBeadRetireClearStuckExit(t *testing.T) {
	t.Parallel()
	h, db, town, id := clearTown(t, string(beads.AgentStateStuck), done.ExitEscalated)
	calls := countBeadCalls(h, db)
	seedTurn(t, town, string(beads.AgentStateStuck), done.ExitEscalated)
	if changed, err := h.ClearStuckExit("myr", "mycat", done.ExitEscalated); err != nil || !changed {
		t.Fatalf("ClearStuckExit = %v, %v; want true, nil", changed, err)
	}
	wantNoBeadCalls(t, calls)
	wantBead(t, db, id, string(beads.AgentStateStuck), done.ExitEscalated)
	if rec, err := intent.Read(town, clearSeat); err != nil || rec.TurnState != "" || rec.ExitType != "" || !rec.TurnEndedAt.Equal(clearEnded) {
		t.Fatalf("record = %+v (read error %v); want turn and exit empty, TurnEndedAt %s", rec, err, clearEnded)
	}
	if err := intent.IngestTurnEnd(town, clearSeat, intent.TurnEnd{TurnState: string(beads.AgentStateStuck), ExitType: done.ExitEscalated}, clearEnded, "gt done", clearEnded.Add(time.Minute)); err != nil {
		t.Fatalf("IngestTurnEnd = %v, want nil", err)
	}
	wantRecord(t, town, "", "")
}

// TestAgentBeadRetireClearStuckExitNoMatchAndError: a record that does not
// match answers false, an unreadable one is an error, and neither makes an
// agent-bead call or rewrites the record.
func TestAgentBeadRetireClearStuckExitNoMatchAndError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, state, exit string
		seed, unreadable  bool
		wantErr           bool
	}{
		{name: "another exit type", state: string(beads.AgentStateStuck), exit: done.ExitDeferred, seed: true},
		{name: "turn state done", state: string(beads.AgentStateDone), exit: done.ExitEscalated, seed: true},
		{name: "no record at all"},
		{name: "unreadable record", state: string(beads.AgentStateStuck), exit: done.ExitEscalated, seed: true, unreadable: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, db, town, id := clearTown(t, string(beads.AgentStateStuck), done.ExitEscalated)
			calls := countBeadCalls(h, db)
			if tc.seed {
				seedTurn(t, town, tc.state, tc.exit)
			}
			broken := []byte("{not json")
			if tc.unreadable {
				if err := os.WriteFile(clearSeat.Path(town), broken, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			changed, err := h.ClearStuckExit("myr", "mycat", done.ExitEscalated)
			if tc.wantErr {
				if err == nil || changed {
					t.Fatalf("ClearStuckExit = %v, %v; want false, an error", changed, err)
				}
			} else if err != nil || changed {
				t.Fatalf("ClearStuckExit = %v, %v; want false, nil", changed, err)
			}
			wantNoBeadCalls(t, calls)
			wantBead(t, db, id, string(beads.AgentStateStuck), done.ExitEscalated)
			if tc.unreadable {
				if after, err := os.ReadFile(clearSeat.Path(town)); err != nil || string(after) != string(broken) {
					t.Fatalf("unreadable record rewritten to %s (read error %v)", after, err)
				}
				return
			}
			if !tc.seed {
				if _, err := os.ReadFile(clearSeat.Path(town)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("record file exists (read error %v); want it never created", err)
				}
				return
			}
			wantRecord(t, town, tc.state, tc.exit)
		})
	}
}

// TestAgentBeadRetireClearStuckExitRecordAnswers: after ClearStuckExit, AgentRecord answers from the record's open sling or work bead, not the agent bead.
func TestAgentBeadRetireClearStuckExitRecordAnswers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		record   intent.Record
		wantHook string
	}{
		{"open sling", intent.Record{SlungBead: "gt-slung", SlungAt: clearEnded.Add(-time.Minute), TurnState: string(beads.AgentStateStuck), ExitType: done.ExitDeferred}, "gt-slung"},
		{"work bead", intent.Record{WorkBead: "gt-held", TurnState: string(beads.AgentStateStuck), ExitType: done.ExitDeferred}, "gt-held"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, db, town, id := clearTown(t, string(beads.AgentStateStuck), done.ExitDeferred)
			calls := countBeadCalls(h, db)
			calls.agentID = id
			h.d.openWorkBeads = func([]string, time.Duration) workBeadReader { return calls }
			if _, err := intent.Update(town, clearSeat, func(r *intent.Record) error { *r = tc.record; return nil }); err != nil {
				t.Fatalf("seed the record: %v", err)
			}
			if changed, err := h.ClearStuckExit("myr", "mycat", done.ExitDeferred); err != nil || !changed {
				t.Fatalf("ClearStuckExit = %v, %v; want true, nil", changed, err)
			}
			rec, err := h.AgentRecord("myr", "mycat")
			if err != nil {
				t.Fatalf("AgentRecord: %v", err)
			}
			if rec.ExitType != "" || rec.State == string(beads.AgentStateStuck) || rec.HookBead != tc.wantHook {
				t.Fatalf("AgentRecord = %+v; want exit empty, state not stuck and hook %q", rec, tc.wantHook)
			}
			if calls.agentCalls != 0 {
				t.Fatalf("agent-bead reads = %d; want none: the record answers", calls.agentCalls)
			}
		})
	}
}

// TestTurnEndClearFails: an unwritable record errors with its file and the
// agent bead unchanged, and a retry after repair clears it.
func TestTurnEndClearFails(t *testing.T) {
	t.Parallel()
	h, db, town, id := clearTown(t, string(beads.AgentStateStuck), done.ExitEscalated)
	calls := countBeadCalls(h, db)
	seedTurn(t, town, string(beads.AgentStateStuck), done.ExitEscalated)
	// A file where the record's lock directory belongs fails the record write.
	blocked := filepath.Join(town, ".runtime", "locks")
	if err := os.RemoveAll(blocked); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blocked, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if changed, err := h.ClearStuckExit("myr", "mycat", done.ExitEscalated); err == nil || changed {
		t.Fatalf("ClearStuckExit = %v, %v; want false, an error", changed, err)
	}
	wantNoBeadCalls(t, calls)
	wantBead(t, db, id, string(beads.AgentStateStuck), done.ExitEscalated)
	wantRecord(t, town, string(beads.AgentStateStuck), done.ExitEscalated)
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	if changed, err := h.ClearStuckExit("myr", "mycat", done.ExitEscalated); err != nil || !changed {
		t.Fatalf("ClearStuckExit after repair = %v, %v; want true, nil", changed, err)
	}
	wantNoBeadCalls(t, calls)
	wantBead(t, db, id, string(beads.AgentStateStuck), done.ExitEscalated)
	wantRecord(t, town, "", "")
}
