package cmd

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/land"
)

// turnEndNoteStore records each AppendNotes call and fails it when set, so a
// test can tell the TURN END write from a skip and drive its warning branch.
type turnEndNoteStore struct {
	beads.Client
	appends []string
	fail    error
}

func (s *turnEndNoteStore) AppendNotes(id, note string) error {
	s.appends = append(s.appends, id)
	if s.fail != nil {
		return s.fail
	}
	return s.Client.AppendNotes(id, note)
}

// A completed gt done leaves one TURN END note on the hooked bead with the
// seat, state, exit and cleanup the same turn recorded (gt-lu937g).
func TestTurnEndNoteFromCmdWrites(t *testing.T) {
	t.Parallel()
	townRoot, db := doneIntentTown(t)
	env := doneIntentEnv(t, &turnEndNoteStore{Client: db}, new([]string))
	if _, err := updateAgentStateOnDoneIn(env, filepath.Join(townRoot, "gastown"), townRoot, done.ExitCompleted, "gt-base-123", pendingForExit(done.ExitCompleted)); err != nil {
		t.Fatalf("gt done: %v", err)
	}
	bead, err := db.Show("gt-base-123")
	if err != nil {
		t.Fatalf("show the hooked bead: %v", err)
	}
	note, ok := land.ParseTurnEndNote(bead.Notes, "gastown/polecats/nux")
	note.Ended = time.Time{}
	want := land.TurnEndNote{Seat: "gastown/polecats/nux", State: string(beads.AgentStateDone), Exit: done.ExitCompleted, Cleanup: "clean"}
	if !ok || note != want || strings.Count(bead.Notes, land.TurnEndMarker) != 1 {
		t.Fatalf("hooked bead wants one TURN END %+v:\n%s", want, bead.Notes)
	}
}

// A close the bead refuses fatally leaves through the deferred retry write,
// which records the exit type and cleanup status with an empty state: the
// note carries those facts and nothing claims the turn finished (gt-lu937g).
func TestTurnEndNoteFromCmdRetryWrite(t *testing.T) {
	t.Parallel()
	townRoot := doneBatchTown(t)
	db := beadsfake.New(beadsfake.WithPrefix("gt"))
	// gt:keep marks a bead automated completion must not close, so the close
	// is refused fatally and the state write never reaches its final record.
	db.Seed(doneAgentBead(), beads.Issue{ID: "gt-base-123", Title: "Base bead", Status: string(beads.StatusHooked), Labels: []string{"gt:keep"}})
	env := doneIntentEnv(t, db, new([]string))
	if _, err := updateAgentStateOnDoneIn(env, filepath.Join(townRoot, "gastown"), townRoot, done.ExitCompleted, "gt-base-123", pendingForExit(done.ExitCompleted)); err == nil {
		t.Fatal("gt done closed a gt:keep bead: want the fatal close refusal that drives the retry write")
	}
	bead, err := db.Show("gt-base-123")
	if err != nil {
		t.Fatalf("show the hooked bead: %v", err)
	}
	note, ok := land.ParseTurnEndNote(bead.Notes, "gastown/polecats/nux")
	note.Ended = time.Time{}
	want := land.TurnEndNote{Seat: "gastown/polecats/nux", Exit: done.ExitCompleted, Cleanup: "clean"}
	if !ok || note != want || strings.Count(bead.Notes, land.TurnEndMarker) != 1 {
		t.Fatalf("retry write wants one TURN END with empty State and exit/cleanup %+v:\n%s", want, bead.Notes)
	}
}

// Only a polecat with a work bead gets the note: a crew run has no seat and a
// turn with no work bead writes nowhere, so neither touches the store.
func TestTurnEndNoteFromCmdSkipped(t *testing.T) {
	t.Parallel()
	base := beads.Issue{ID: "gt-base-123", Title: "Base bead", Status: string(beads.StatusHooked)}
	crew := beads.Issue{ID: "gt-gastown-crew-bob", Title: "Crew bob", Status: "open", Labels: []string{"gt:agent"}, Description: beads.FormatAgentDescription("Crew bob", &beads.AgentFields{RoleType: "crew", Rig: "gastown", AgentState: "working", HookBead: "gt-base-123"})}
	tests := []struct {
		name, issueID string
		env           map[string]string
		seed          []beads.Issue
	}{
		{"non-polecat role", "gt-base-123", map[string]string{"GT_ROLE": "crew", "GT_RIG": "gastown", "GT_CREW": "bob"}, []beads.Issue{crew, base}},
		{"empty bead id", "", map[string]string{"GT_ROLE": "polecat", "GT_RIG": "gastown", "GT_POLECAT": "nux"}, []beads.Issue{doneAgentBead(), base}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			townRoot := doneBatchTown(t)
			db := beadsfake.New(beadsfake.WithPrefix("gt"))
			for _, is := range tt.seed {
				db.Seed(is)
			}
			store := &turnEndNoteStore{Client: db}
			env := doneIntentEnv(t, store, new([]string))
			env.getenv = envMap(tt.env)
			if _, err := updateAgentStateOnDoneIn(env, filepath.Join(townRoot, "gastown"), townRoot, done.ExitCompleted, tt.issueID, pendingForExit(done.ExitCompleted)); err != nil {
				t.Fatalf("gt done: %v", err)
			}
			bead, err := db.Show("gt-base-123")
			if err != nil {
				t.Fatalf("show gt-base-123: %v", err)
			}
			if len(store.appends) != 0 || strings.Contains(bead.Notes, land.TurnEndMarker) {
				t.Errorf("a skipped note was written: appends %v, notes:\n%s", store.appends, bead.Notes)
			}
		})
	}
}

// A failed append warns with the bead and says the host will not see the turn
// end; the state update still finishes as before (gt-lu937g).
func TestTurnEndNoteFromCmdAppendFails(t *testing.T) {
	t.Parallel()
	townRoot, db := doneIntentTown(t)
	var warned []string
	store := &turnEndNoteStore{Client: db, fail: errors.New("dolt unavailable")}
	env := doneIntentEnv(t, store, &warned)
	consumed, err := updateAgentStateOnDoneIn(env, filepath.Join(townRoot, "gastown"), townRoot, done.ExitCompleted, "gt-base-123", pendingForExit(done.ExitCompleted))
	if err != nil || !consumed {
		t.Fatalf("gt done over a failed append = (%v, %v), want (true, nil)", consumed, err)
	}
	joined := strings.Join(warned, "\n")
	if !strings.Contains(joined, "gt-base-123") || !strings.Contains(joined, "the host will not see this turn end") {
		t.Errorf("warnings do not name the bead and its lost turn end:\n%s", joined)
	}
	agent, err := db.Show("gt-gastown-polecat-nux")
	if err != nil {
		t.Fatalf("show the agent bead: %v", err)
	}
	if got := beads.ParseAgentFields(agent.Description).AgentState; got != string(beads.AgentStateDone) {
		t.Errorf("agent_state = %q, want done after the failed append", got)
	}
	// The turn's end also lands on the seat's intent record; the agent bead
	// mirrors it.
	rec := readDoneIntent(t, townRoot)
	if rec.TurnState != string(beads.AgentStateDone) {
		t.Errorf("turn_state = %q, want done after the failed append", rec.TurnState)
	}
}
