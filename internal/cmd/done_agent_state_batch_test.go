package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/seatfacts"
	"github.com/steveyegge/gastown/internal/session"
)

// updateCountingClient counts the Update calls that reach one bead. Every
// agent-bead field write is one Update and so one Dolt commit.
type updateCountingClient struct {
	beads.Client
	id      string
	updates *atomic.Int32
}

func (c updateCountingClient) Update(id string, opts beads.UpdateOptions) error {
	if id == c.id {
		c.updates.Add(1)
	}
	return c.Client.Update(id, opts)
}

// pendingCompletion is what gt done's reportDone hands the state write: the
// completion metadata and cleanup_status.
func pendingCompletion() beads.AgentFieldUpdates {
	pending := beads.CompletionUpdates(&beads.CompletionMetadata{
		ExitType:       done.ExitCompleted,
		Branch:         "polecat/nux/gt-base-123+abc",
		HookBead:       "gt-base-123",
		CompletionTime: "2026-10-13T12:00:00Z",
	})
	clean := "clean"
	pending.CleanupStatus = &clean
	return pending
}

func doneBatchTown(t *testing.T) string {
	t.Helper()
	townRoot := t.TempDir()
	for _, dir := range []string{"mayor", filepath.Join(".beads", "locks"), "gastown"} {
		if err := os.MkdirAll(filepath.Join(townRoot, dir), 0755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	routes := `{"prefix":"gt-","path":"gastown"}` + "\n"
	if err := os.WriteFile(filepath.Join(townRoot, ".beads", "routes.jsonl"), []byte(routes), 0644); err != nil {
		t.Fatalf("write routes.jsonl: %v", err)
	}
	return townRoot
}

// TestAgentBeadRetireFinalWrite: gt done's completion writes only the seat's
// intent record. For COMPLETED, DEFERRED and ESCALATED the agent-bead store
// sees no write: the final field write that cleared hook_bead, set
// agent_state and carried the completion metadata is gone, so nothing mirrors
// the record onto the bead (gt-4xcr46). The record still holds the turn's end.
func TestAgentBeadRetireFinalWrite(t *testing.T) {
	t.Parallel()
	exits := []struct{ exit, turnState string }{
		{done.ExitCompleted, string(beads.AgentStateDone)},
		{done.ExitDeferred, string(beads.AgentStateStuck)},
		{done.ExitEscalated, string(beads.AgentStateStuck)},
	}
	for _, tt := range exits {
		t.Run(tt.exit, func(t *testing.T) {
			t.Parallel()
			townRoot, db := doneIntentTown(t)
			var updates atomic.Int32
			agentDB := updateCountingClient{Client: db, id: "gt-gastown-polecat-nux", updates: &updates}
			env := doneIntentEnv(t, agentDB, new([]string))
			env.source = func(string, string) beads.Client { return db }

			consumed, err := updateAgentStateOnDoneIn(env, filepath.Join(townRoot, "gastown"), townRoot, tt.exit, "gt-base-123", pendingForExit(tt.exit))
			if err != nil {
				t.Fatalf("gt done %s: %v", tt.exit, err)
			}
			if !consumed {
				t.Error("consumed = false: the turn end was recorded, so the caller must not write it again")
			}
			if got := updates.Load(); got != 0 {
				t.Errorf("agent bead written %d times for %s, want 0: the seat's record is the only completion write", got, tt.exit)
			}
			rec := readDoneIntent(t, townRoot)
			if rec.TurnState != tt.turnState || rec.ExitType != tt.exit {
				t.Errorf("record = turn_state %q exit_type %q, want %q and %q", rec.TurnState, rec.ExitType, tt.turnState, tt.exit)
			}
		})
	}
}

// TestAgentBeadRetireRefusedCloseRecord: a gt done that stops before the final
// record write — a fatally refused close — still leaves the turn's end on the
// seat's intent record and leaves the agent bead as it was. The record is what
// a slot's reclaim reads, so the bead needs no copy of its facts. The defer
// keeps its empty TurnState: a refused turn leaves the session up to retry it,
// so no agent state has ended (gt-pnce0z).
func TestAgentBeadRetireRefusedCloseRecord(t *testing.T) {
	t.Parallel()
	readErr := errors.New("dial tcp 127.0.0.1:3307: connection refused")
	tests := []struct {
		name          string
		readErr       error
		noCleanup     bool
		wantConsumed  bool
		wantTurnState string
		wantCleanup   string
	}{
		{
			name:          "fatal close refusal",
			readErr:       readErr,
			wantConsumed:  true,
			wantTurnState: "",
			wantCleanup:   "clean",
		},
		{
			// The pending carries no cleanup status: the record records none, and
			// the reclaim reads that empty status, not the bead's stale dirty.
			name:          "fatal close refusal without cleanup status",
			readErr:       readErr,
			noCleanup:     true,
			wantConsumed:  true,
			wantTurnState: "",
			wantCleanup:   "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			townRoot := doneBatchTown(t)
			db := beadsfake.New(beadsfake.WithPrefix("gt"))
			db.Seed(doneAgentBead(), beads.Issue{ID: "gt-base-123", Title: "Base bead", Status: string(beads.StatusHooked)})
			// reportDone only runs after the branch was submitted, so the
			// seat's record already names the work bead pending landing; the
			// reclaim reads the record from that fact when no turn state is
			// recorded.
			if err := intent.MarkSubmitted(townRoot, doneIntentSeat, "gt-base-123", "gt done", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
				t.Fatalf("mark the work bead submitted: %v", err)
			}

			source := beads.Client(db)
			if tt.readErr != nil {
				source = showFailsClient{Client: db, id: "gt-base-123", err: tt.readErr}
			}
			var warned []string
			env := doneIntentEnv(t, db, &warned)
			env.source = func(string, string) beads.Client { return source }

			pending := pendingCompletion()
			if tt.noCleanup {
				pending.CleanupStatus = nil
			}
			consumed, err := updateAgentStateOnDoneIn(env, filepath.Join(townRoot, "gastown"), townRoot, done.ExitCompleted, "gt-base-123", pending)
			switch {
			case tt.readErr != nil && !errors.Is(err, tt.readErr):
				t.Fatalf("error = %v, want the read failure", err)
			case tt.readErr == nil && err != nil:
				t.Fatalf("gt done = %v, want nil", err)
			}
			if consumed != tt.wantConsumed {
				t.Errorf("consumed = %v, want %v: consumed follows whether the turn end was recorded", consumed, tt.wantConsumed)
			}

			rec := readDoneIntent(t, townRoot)
			if rec.TurnState != tt.wantTurnState {
				t.Errorf("turn_state = %q, want %q", rec.TurnState, tt.wantTurnState)
			}
			if rec.ExitType != done.ExitCompleted {
				t.Errorf("exit_type = %q, want %s", rec.ExitType, done.ExitCompleted)
			}
			if rec.CleanupStatus != tt.wantCleanup {
				t.Errorf("cleanup_status = %q, want %q", rec.CleanupStatus, tt.wantCleanup)
			}
			if rec.LastWorkBead != "gt-base-123" {
				t.Errorf("last_work_bead = %q, want gt-base-123", rec.LastWorkBead)
			}

			// The reclaim view: the record answers its own cleanup status though
			// the agent bead still holds a stale dirty, so the slot is never freed
			// as clean on the strength of the bead a refused path left alone, and
			// a record that carries no status is not filled from the bead.
			facts, err := seatfacts.Read(townRoot, doneIntentSeat)
			if err != nil {
				t.Fatalf("read the seat facts: %v", err)
			}
			fields, err := seatAgentFields("gastown/polecats/nux",
				func() (seatfacts.Facts, error) { return facts, nil },
				func() (session.SandboxRecord, bool, error) { return session.SandboxRecord{}, false, nil },
				&beads.AgentFields{CleanupStatus: "dirty"})
			if err != nil {
				t.Fatalf("seatAgentFields: %v", err)
			}
			if fields.CleanupStatus != tt.wantCleanup {
				t.Errorf("reclaim sees cleanup_status = %q, want %q from the record, not the bead's stale dirty", fields.CleanupStatus, tt.wantCleanup)
			}
		})
	}
}

// TestDoneAgentStateLeavesPendingToTheCallerWhenItCannotAddressTheBead: with no
// role to find the agent bead by, nothing is written here and consumed says so,
// so gt done records the turn's end itself.
func TestDoneAgentStateLeavesPendingToTheCallerWhenItCannotAddressTheBead(t *testing.T) {
	t.Parallel()
	townRoot := doneBatchTown(t)
	db := beadsfake.New(beadsfake.WithPrefix("gt"))
	db.Seed(doneAgentBead())
	env := doneStateEnv{
		getenv: envMap(nil),
		routed: func(string) beads.Client { return db },
		purge:  func(string, string) {},
	}

	consumed, err := updateAgentStateOnDoneIn(env, filepath.Join(townRoot, "gastown"), townRoot, done.ExitCompleted, "gt-base-123", pendingCompletion())
	if err != nil {
		t.Fatalf("gt done: %v", err)
	}
	if consumed {
		t.Error("consumed = true with nothing written")
	}
}
