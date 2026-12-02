package daemon

import (
	"errors"
	"os"
	"path/filepath"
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

// clearTown files the seat's agent bead and returns a host, its fake, the town and the bead id.
func clearTown(t *testing.T, state, exit string) (*patrolScanHost, *beadsfake.Fake, string, string) {
	t.Helper()
	town, db := t.TempDir(), beadsfake.New()
	id := beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(town, "myr"), "myr", "mycat")
	db.Seed(beads.Issue{ID: id, Description: beads.FormatAgentDescription("mycat", &beads.AgentFields{RoleType: constants.RolePolecat, Rig: "myr", AgentState: state, ExitType: exit})})
	return &patrolScanHost{d: &Daemon{config: &Config{TownRoot: town}}, openRecoveryBeads: func([]string) beads.Client { return db }}, db, town, id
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
	if f := beads.ParseAgentFields(is.Description); f == nil || string(beads.AgentState(f.AgentState)) != state || f.ExitType != exit {
		t.Fatalf("agent bead fields = %+v; want state %q exit %q", f, state, exit)
	}
}

func wantRecord(t *testing.T, town, state, exit string) {
	t.Helper()
	rec, err := intent.Read(town, clearSeat)
	if err != nil || rec.TurnState != state || rec.ExitType != exit {
		t.Fatalf("record = %+v (read error %v); want turn %q exit %q", rec, err, state, exit)
	}
}

// TestTurnEndClearRecord: the record's stuck facts clear with the bead's, and a
// later note with the same ended time does not restore them.
func TestTurnEndClearRecord(t *testing.T) {
	t.Parallel()
	h, db, town, id := clearTown(t, string(beads.AgentStateStuck), done.ExitEscalated)
	seedTurn(t, town, string(beads.AgentStateStuck), done.ExitEscalated)
	if changed, err := h.ClearStuckExit("myr", "mycat", done.ExitEscalated); err != nil || !changed {
		t.Fatalf("ClearStuckExit = %v, %v; want true, nil", changed, err)
	}
	wantBead(t, db, id, string(beads.AgentStateIdle), "")
	if rec, err := intent.Read(town, clearSeat); err != nil || rec.TurnState != "" || rec.ExitType != "" || !rec.TurnEndedAt.Equal(clearEnded) {
		t.Fatalf("record = %+v (read error %v); want turn and exit empty, TurnEndedAt %s", rec, err, clearEnded)
	}
	if err := intent.IngestTurnEnd(town, clearSeat, intent.TurnEnd{TurnState: string(beads.AgentStateStuck), ExitType: done.ExitEscalated}, clearEnded, "gt done", clearEnded.Add(time.Minute)); err != nil {
		t.Fatalf("IngestTurnEnd = %v, want nil", err)
	}
	wantRecord(t, town, "", "")
}

// TestTurnEndClearLeavesOther: another exit type, a turn that ended done, or no
// record at all answers false and writes nothing, even though the agent bead
// reads stuck: the record alone decides.
func TestTurnEndClearLeavesOther(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, state, exit string
		seed              bool
	}{
		{"another exit type", string(beads.AgentStateStuck), done.ExitDeferred, true},
		{"turn state done", string(beads.AgentStateDone), done.ExitEscalated, true},
		{"no record at all", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, db, town, id := clearTown(t, string(beads.AgentStateStuck), done.ExitEscalated)
			var before []byte
			if tc.seed {
				seedTurn(t, town, tc.state, tc.exit)
				data, err := os.ReadFile(clearSeat.Path(town))
				if err != nil {
					t.Fatal(err)
				}
				before = data
			}
			if changed, err := h.ClearStuckExit("myr", "mycat", done.ExitEscalated); err != nil || changed {
				t.Fatalf("ClearStuckExit = %v, %v; want false, nil", changed, err)
			}
			wantBead(t, db, id, string(beads.AgentStateStuck), done.ExitEscalated)
			after, err := os.ReadFile(clearSeat.Path(town))
			if !tc.seed {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("record file = %q, %v; want it never created", after, err)
				}
				return
			}
			if err != nil || string(after) != string(before) {
				t.Fatalf("record = %s (read error %v); want it unchanged at %s", after, err, before)
			}
		})
	}
}

type failingUpdateClient struct {
	beads.Client
	err error
}

func (c failingUpdateClient) Update(string, beads.UpdateOptions) error { return c.err }

// TestTurnEndClearFails: an unwritable record errors with the bead untouched
// and a retry after repair finishes it; a failed bead update errors after the
// record clears; an unreadable record errors with its bytes unchanged.
func TestTurnEndClearFails(t *testing.T) {
	t.Parallel()
	t.Run("record write fails", func(t *testing.T) {
		t.Parallel()
		h, db, town, id := clearTown(t, string(beads.AgentStateStuck), done.ExitEscalated)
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
		// The bead reset runs first and succeeds; the failed record clear
		// leaves the record stuck, so the next pass retries the repeatable
		// reset and then the clear.
		wantBead(t, db, id, string(beads.AgentStateIdle), "")
		wantRecord(t, town, string(beads.AgentStateStuck), done.ExitEscalated)
		if err := os.Remove(blocked); err != nil {
			t.Fatal(err)
		}
		if changed, err := h.ClearStuckExit("myr", "mycat", done.ExitEscalated); err != nil || !changed {
			t.Fatalf("ClearStuckExit after repair = %v, %v; want true, nil", changed, err)
		}
		wantBead(t, db, id, string(beads.AgentStateIdle), "")
		wantRecord(t, town, "", "")
	})
	t.Run("bead update fails", func(t *testing.T) {
		t.Parallel()
		h, db, town, id := clearTown(t, string(beads.AgentStateStuck), done.ExitEscalated)
		seedTurn(t, town, string(beads.AgentStateStuck), done.ExitEscalated)
		h.openRecoveryBeads = func([]string) beads.Client { return failingUpdateClient{Client: db, err: errors.New("refused")} }
		if changed, err := h.ClearStuckExit("myr", "mycat", done.ExitEscalated); err == nil || changed {
			t.Fatalf("ClearStuckExit = %v, %v; want false, an error", changed, err)
		}
		// The failed reset runs before the record clear, so the record is
		// untouched and the next pass retries both.
		wantRecord(t, town, string(beads.AgentStateStuck), done.ExitEscalated)
		wantBead(t, db, id, string(beads.AgentStateStuck), done.ExitEscalated)
	})
	t.Run("record unreadable", func(t *testing.T) {
		t.Parallel()
		h, db, town, id := clearTown(t, string(beads.AgentStateStuck), done.ExitEscalated)
		seedTurn(t, town, string(beads.AgentStateStuck), done.ExitEscalated)
		broken := []byte("{not json")
		if err := os.WriteFile(clearSeat.Path(town), broken, 0o644); err != nil {
			t.Fatal(err)
		}
		if changed, err := h.ClearStuckExit("myr", "mycat", done.ExitEscalated); err == nil || changed {
			t.Fatalf("ClearStuckExit = %v, %v; want false, an error", changed, err)
		}
		wantBead(t, db, id, string(beads.AgentStateStuck), done.ExitEscalated)
		if after, err := os.ReadFile(clearSeat.Path(town)); err != nil || string(after) != string(broken) {
			t.Fatalf("unreadable record rewritten to %s (read error %v)", after, err)
		}
	})
}
