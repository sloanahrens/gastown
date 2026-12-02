package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
)

// seatReadOverTown is the seat read over the town's record and canned beads.
func seatReadOverTown(beadFields *beads.AgentFields, beadErr error, work string) poolSeatReads {
	return poolSeatReads{
		agentBead: func(beads.Client, string) (*beads.Issue, *beads.AgentFields, error) {
			return &beads.Issue{ID: "gt-gastown-polecat-ember"}, beadFields, beadErr
		},
		assigned: func(assignedIssueLookup, string, string) polecatActiveWorkEvidence {
			return polecatActiveWorkEvidence{}
		},
		show: func(_ beads.Client, id string) (*beads.Issue, error) {
			if id != work {
				return nil, beads.ErrNotFound
			}
			return &beads.Issue{ID: id, Status: string(beads.StatusHooked)}, nil
		},
		seatFields: townSeatAgentFields,
	}
}

// TestPoolSeatRecordRecord: a working seat recorded only in the intent record is
// held with its work bead, though its agent bead read failed.
func TestPoolSeatRecordRecord(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if _, err := intent.Update(town, intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}, func(r *intent.Record) error { r.SlungBead = "gt-record-work"; return nil }); err != nil {
		t.Fatalf("writing the intent record: %v", err)
	}
	reads := seatReadOverTown(nil, errors.New("bd show: no agent bead"), "gt-record-work")
	state, err := poolPolecatSeatStateWith(town, "gastown", "ember", reads)
	if err != nil || !state.HookHeld || state.HookedBead != "gt-record-work" {
		t.Fatalf("state = %+v, err = %v, want the record's slung bead", state, err)
	}
}

// TestPoolSeatRecordSilent: a silent record judges the agent bead, and a failed
// bead read with no record is still the bead's error.
func TestPoolSeatRecordSilent(t *testing.T) {
	t.Parallel()
	t.Run("the agent bead answers", func(t *testing.T) {
		fields := &beads.AgentFields{AgentState: "working", HookBead: "gt-bead-work", CleanupStatus: "clean"}
		reads := seatReadOverTown(fields, nil, "gt-bead-work")
		state, err := poolPolecatSeatStateWith(t.TempDir(), "gastown", "ember", reads)
		if err != nil || !state.HookHeld || state.HookedBead != "gt-bead-work" {
			t.Fatalf("state = %+v, err = %v, want the agent bead's hook", state, err)
		}
	})
	t.Run("the bead read failed", func(t *testing.T) {
		reads := seatReadOverTown(nil, errors.New("bd show: boom"), "")
		if _, err := poolPolecatSeatStateWith(t.TempDir(), "gastown", "ember", reads); err == nil || !strings.Contains(err.Error(), "bd show: boom") {
			t.Fatalf("error = %v, want the bead read's error", err)
		}
	})
}

// TestPoolSeatRecordUnreadable: an unreadable record returns an error naming the
// seat and no measured disposition, so the seat is never read free or finished.
func TestPoolSeatRecordUnreadable(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	path := intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}.Path(town)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"turn_state": "done"`), 0o644); err != nil {
		t.Fatal(err)
	}
	reads := seatReadOverTown(&beads.AgentFields{AgentState: "idle", CleanupStatus: "clean"}, nil, "")
	state, err := poolPolecatSeatStateWith(town, "gastown", "ember", reads)
	if err == nil || !strings.Contains(err.Error(), "gastown/polecats/ember") {
		t.Fatalf("error = %v, want it naming gastown/polecats/ember", err)
	}
	if state.DeadRead {
		t.Errorf("state = %+v, want no measured disposition on the record's error", state)
	}
}

// seatReadsOverWork is the seat read's collaborators with the work bead live.
func seatReadsOverWork(work string) poolSeatReads {
	return poolSeatReads{
		assigned: func(assignedIssueLookup, string, string) polecatActiveWorkEvidence {
			return polecatActiveWorkEvidence{}
		},
		show: func(_ beads.Client, id string) (*beads.Issue, error) {
			if id != work {
				return nil, beads.ErrNotFound
			}
			return &beads.Issue{ID: id, Status: string(beads.StatusHooked)}, nil
		},
	}
}

// TestAgentBeadRetirePoolSeatPinRecord pins that a seat's state and work come from
// seatFields when the agent bead read answers no bead: the twin of each agent-bead
// row must read the seat exactly as that row does.
func TestAgentBeadRetirePoolSeatPinRecord(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		fields *beads.AgentFields
		work   string
	}{
		{"a working seat holds the work its hook names", &beads.AgentFields{AgentState: "working", HookBead: "gt-retire-work", CleanupStatus: "clean"}, "gt-retire-work"},
		{"an idle seat with no hook holds no work", &beads.AgentFields{AgentState: "idle", CleanupStatus: "clean"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			row := seatReadsOverWork(c.work)
			row.agentBead = func(beads.Client, string) (*beads.Issue, *beads.AgentFields, error) {
				return &beads.Issue{ID: "gt-gastown-polecat-ember"}, c.fields, nil
			}
			want, err := poolPolecatSeatStateWith(town, "gastown", "ember", row)
			if err != nil {
				t.Fatalf("agent bead row: %v", err)
			}
			twin := seatReadsOverWork(c.work)
			twin.agentBead = func(beads.Client, string) (*beads.Issue, *beads.AgentFields, error) { return nil, nil, nil }
			twin.seatFields = func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) {
				return c.fields, nil
			}
			got, err := poolPolecatSeatStateWith(town, "gastown", "ember", twin)
			if err != nil {
				t.Fatalf("seatFields twin: %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("seatFields twin read %+v, want the agent bead row's %+v", got, want)
			}
			if got.HookedBead != c.work {
				t.Fatalf("seatFields twin held %q, want the work %q", got.HookedBead, c.work)
			}
		})
	}
}

// TestAgentBeadRetirePoolSeatPinError pins that a failed seatFields read is the
// seat's error, never a free or finished seat.
func TestAgentBeadRetirePoolSeatPinError(t *testing.T) {
	t.Parallel()
	readErr := errors.New("intent record unreadable")
	cases := []struct {
		name   string
		fields *beads.AgentFields
	}{
		{"the agent bead answers", &beads.AgentFields{AgentState: "done", CleanupStatus: "clean"}},
		{"the agent bead answers no bead", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			reads := seatReadsOverWork("")
			reads.agentBead = func(beads.Client, string) (*beads.Issue, *beads.AgentFields, error) { return nil, c.fields, nil }
			reads.seatFields = func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) {
				return nil, readErr
			}
			state, err := poolPolecatSeatStateWith(t.TempDir(), "gastown", "ember", reads)
			if !errors.Is(err, readErr) {
				t.Fatalf("state = %+v, err = %v, want the seatFields read's error", state, err)
			}
		})
	}
}
