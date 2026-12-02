package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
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

// TestDoneAgentStateWritesTheAgentBeadOnce: completion metadata, cleanup_status,
// the hook clear and the final agent_state are one write, not four. Each
// agent-bead write is a Dolt commit, and gt done's four were most of a polecat
// run's agent-bead churn (gt-f77fr).
func TestDoneAgentStateWritesTheAgentBeadOnce(t *testing.T) {
	t.Parallel()
	townRoot := doneBatchTown(t)
	db := beadsfake.New(beadsfake.WithPrefix("gt"))
	db.Seed(doneAgentBead(), beads.Issue{ID: "gt-base-123", Title: "Base bead", Status: string(beads.StatusHooked)})

	var updates atomic.Int32
	agentDB := updateCountingClient{Client: db, id: "gt-gastown-polecat-nux", updates: &updates}
	env := doneStateEnv{
		getenv: envMap(map[string]string{"GT_ROLE": "polecat", "GT_RIG": "gastown", "GT_POLECAT": "nux"}),
		routed: func(string) beads.Client { return agentDB },
		source: func(string, string) beads.Client { return db },
		purge:  func(string, string) {},
	}

	consumed, err := updateAgentStateOnDoneIn(env, filepath.Join(townRoot, "gastown"), townRoot, done.ExitCompleted, "gt-base-123", pendingCompletion())
	if err != nil {
		t.Fatalf("gt done: %v", err)
	}
	if !consumed {
		t.Error("consumed = false: the caller would write the completion metadata a second time")
	}
	if got := updates.Load(); got != 1 {
		t.Errorf("agent bead written %d times, want 1", got)
	}

	agent, err := db.Show("gt-gastown-polecat-nux")
	if err != nil {
		t.Fatalf("show agent bead: %v", err)
	}
	// The turn's end, its exit type and cleanup status, and the work bead are
	// read from the seat's intent record; the agent bead mirrors them.
	rec := readDoneIntent(t, townRoot)
	if rec.TurnState != string(beads.AgentStateDone) {
		t.Errorf("turn_state = %q, want done", rec.TurnState)
	}
	if rec.CleanupStatus != "clean" {
		t.Errorf("cleanup_status = %q, want clean", rec.CleanupStatus)
	}
	if rec.ExitType != done.ExitCompleted {
		t.Errorf("exit_type = %q, want %s", rec.ExitType, done.ExitCompleted)
	}
	if rec.LastWorkBead != "gt-base-123" {
		t.Errorf("last_work_bead = %q, want gt-base-123", rec.LastWorkBead)
	}
	fields := beads.ParseAgentFields(agent.Description)
	if fields.HookBead != "" {
		t.Errorf("hook_bead = %q, want it cleared", fields.HookBead)
	}
	// Branch and completion time have no field in the intent record, so they
	// stay read from the agent bead.
	if fields.Branch != "polecat/nux/gt-base-123+abc" || fields.CompletionTime != "2026-10-13T12:00:00Z" {
		t.Errorf("completion metadata not recorded on the agent bead: %+v", fields)
	}
}

// agentWriteProbe counts the Update calls that reach one agent bead and can
// refuse them, so a test can tell a path that wrote nothing from one whose
// final write was attempted and failed.
type agentWriteProbe struct {
	beads.Client
	id      string
	failErr error
	updates atomic.Int32
}

func (p *agentWriteProbe) Update(id string, opts beads.UpdateOptions) error {
	if id == p.id {
		p.updates.Add(1)
		if p.failErr != nil {
			return p.failErr
		}
	}
	return p.Client.Update(id, opts)
}

// TestAgentBeadRetireRefusedCloseRecord: a gt done that stops before the final
// agent-bead write — a fatally refused close, or that write itself failing —
// still leaves the turn's end on the seat's intent record and leaves the agent
// bead as it was. The record is what a slot's reclaim reads, so dropping the
// bead's copy of the completion metadata and cleanup_status loses no evidence.
// The defer keeps its empty TurnState: a refused turn leaves the session up to
// retry it, so no agent state has ended (gt-pnce0z).
func TestAgentBeadRetireRefusedCloseRecord(t *testing.T) {
	t.Parallel()
	readErr := errors.New("dial tcp 127.0.0.1:3307: connection refused")
	writeErr := errors.New("agent bead write refused")
	tests := []struct {
		name          string
		readErr       error
		finalWriteErr error
		noCleanup     bool
		wantConsumed  bool
		wantTurnState string
		wantCleanup   string
		wantUpdates   int32
	}{
		{
			name:          "fatal close refusal",
			readErr:       readErr,
			wantConsumed:  true,
			wantTurnState: "",
			wantCleanup:   "clean",
			wantUpdates:   0,
		},
		{
			// The turn end was recorded before the mirror write, so consumed is
			// true even though the mirror failed (gt-l6ynbl).
			name:          "failed final write",
			finalWriteErr: writeErr,
			wantConsumed:  true,
			wantTurnState: string(beads.AgentStateDone),
			wantCleanup:   "clean",
			wantUpdates:   1,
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
			wantUpdates:   0,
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

			probe := &agentWriteProbe{Client: db, id: "gt-gastown-polecat-nux", failErr: tt.finalWriteErr}
			source := beads.Client(db)
			if tt.readErr != nil {
				source = showFailsClient{Client: db, id: "gt-base-123", err: tt.readErr}
			}
			var warned []string
			env := doneIntentEnv(t, db, &warned)
			env.routed = func(string) beads.Client { return probe }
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
				t.Fatalf("gt done over a failed final write = %v, want nil", err)
			}
			if consumed != tt.wantConsumed {
				t.Errorf("consumed = %v, want %v: consumed follows whether the turn end was recorded, not the agent-bead mirror", consumed, tt.wantConsumed)
			}
			if got := probe.updates.Load(); got != tt.wantUpdates {
				t.Errorf("agent bead written %d times, want %d", got, tt.wantUpdates)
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
// so gt done writes the completion metadata itself.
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

// TestAgentBeadRetireConsumedWriteFails: the turn end is recorded before the
// agent-bead mirror, so a mirror that fails is warned and leaves consumed true:
// the caller must not write the metadata again (gt-l6ynbl).
func TestAgentBeadRetireConsumedWriteFails(t *testing.T) {
	t.Parallel()
	townRoot, db := doneIntentTown(t)
	probe := &agentWriteProbe{Client: db, id: "gt-gastown-polecat-nux", failErr: errors.New("agent bead write refused")}
	var warned []string
	env := doneIntentEnv(t, probe, &warned)

	consumed, err := updateAgentStateOnDoneIn(env, filepath.Join(townRoot, "gastown"), townRoot, done.ExitCompleted, "gt-base-123", pendingForExit(done.ExitCompleted))
	if err != nil {
		t.Fatalf("gt done over a failed mirror write = %v, want nil", err)
	}
	if !consumed {
		t.Error("consumed = false after the turn end was recorded, want true: the caller would write the metadata a second time")
	}
	if !strings.Contains(strings.Join(warned, "\n"), "couldn't set agent gt-gastown-polecat-nux to done") {
		t.Errorf("the failed mirror write was not warned:\n%s", strings.Join(warned, "\n"))
	}
	// Beside the warning, the record still holds the turn's end: it is written
	// before the agent-bead store is asked, so the failed mirror loses nothing.
	rec := readDoneIntent(t, townRoot)
	if rec.TurnState != string(beads.AgentStateDone) || rec.ExitType != done.ExitCompleted {
		t.Errorf("record = turn_state %q exit_type %q, want done and %s: the turn end is recorded before the agent-bead store is asked", rec.TurnState, rec.ExitType, done.ExitCompleted)
	}
}

// TestAgentBeadRetireConsumedWriteOk: a live agent-bead mirror still returns
// consumed true, as it did before the turn end alone decided it (gt-l6ynbl).
func TestAgentBeadRetireConsumedWriteOk(t *testing.T) {
	t.Parallel()
	townRoot, db := doneIntentTown(t)
	probe := &agentWriteProbe{Client: db, id: "gt-gastown-polecat-nux"}
	var warned []string
	env := doneIntentEnv(t, probe, &warned)

	consumed, err := updateAgentStateOnDoneIn(env, filepath.Join(townRoot, "gastown"), townRoot, done.ExitCompleted, "gt-base-123", pendingForExit(done.ExitCompleted))
	if err != nil {
		t.Fatalf("gt done: %v", err)
	}
	if !consumed {
		t.Error("consumed = false after the agent bead was written, want true")
	}
	if len(warned) != 0 {
		t.Errorf("a clean write warned: %v", warned)
	}
}
