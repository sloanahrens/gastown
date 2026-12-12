package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
)

// seatReadOverTown is the seat read over the town's record, with fields standing
// in for the agent-bead fields townSeatAgentFields falls back to when the record
// is silent.
func seatReadOverTown(fields *beads.AgentFields, work string) poolSeatReads {
	return poolSeatReads{
		seatFields: func(townRoot, rigName, polecatName string, _ *beads.AgentFields) (*beads.AgentFields, error) {
			return townSeatAgentFields(townRoot, rigName, polecatName, fields)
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
	}
}

// TestPoolSeatRecordRecord: a working seat recorded only in the intent record is
// held with its work bead.
func TestPoolSeatRecordRecord(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if _, err := intent.Update(town, intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}, func(r *intent.Record) error { r.SlungBead = "gt-record-work"; return nil }); err != nil {
		t.Fatalf("writing the intent record: %v", err)
	}
	reads := seatReadOverTown(nil, "gt-record-work")
	state, err := poolPolecatSeatStateWith(town, "gastown", "ember", reads)
	if err != nil || !state.HookHeld || state.HookedBead != "gt-record-work" {
		t.Fatalf("state = %+v, err = %v, want the record's slung bead", state, err)
	}
}

// TestPoolSeatRecordSilent: a silent record judges the seat's fields, and a
// failed record read is still the record's error.
func TestPoolSeatRecordSilent(t *testing.T) {
	t.Parallel()
	t.Run("the seat fields answer", func(t *testing.T) {
		fields := &beads.AgentFields{AgentState: "working", HookBead: "gt-bead-work", CleanupStatus: "clean"}
		reads := seatReadOverTown(fields, "gt-bead-work")
		state, err := poolPolecatSeatStateWith(t.TempDir(), "gastown", "ember", reads)
		if err != nil || !state.HookHeld || state.HookedBead != "gt-bead-work" {
			t.Fatalf("state = %+v, err = %v, want the seat fields' hook", state, err)
		}
	})
	t.Run("the record read failed", func(t *testing.T) {
		reads := seatReadOverTown(nil, "")
		reads.seatFields = func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) {
			return nil, errors.New("bd show: boom")
		}
		if _, err := poolPolecatSeatStateWith(t.TempDir(), "gastown", "ember", reads); err == nil || !strings.Contains(err.Error(), "bd show: boom") {
			t.Fatalf("error = %v, want the record read's error", err)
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
	reads := seatReadOverTown(&beads.AgentFields{AgentState: "idle", CleanupStatus: "clean"}, "")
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
// seatFields: a canned read and the town's record read over a silent record must
// read the seat exactly alike.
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
			row.seatFields = func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) {
				return c.fields, nil
			}
			want, err := poolPolecatSeatStateWith(town, "gastown", "ember", row)
			if err != nil {
				t.Fatalf("canned seat fields row: %v", err)
			}
			twin := seatReadsOverWork(c.work)
			twin.seatFields = func(townRoot, rigName, polecatName string, _ *beads.AgentFields) (*beads.AgentFields, error) {
				return townSeatAgentFields(townRoot, rigName, polecatName, c.fields)
			}
			got, err := poolPolecatSeatStateWith(town, "gastown", "ember", twin)
			if err != nil {
				t.Fatalf("record read twin: %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("record read twin read %+v, want the canned row's %+v", got, want)
			}
			if got.HookedBead != c.work {
				t.Fatalf("record read twin held %q, want the work %q", got.HookedBead, c.work)
			}
		})
	}
}

// TestAgentBeadRetirePoolSeatPinError pins that a failed seatFields read is the
// seat's error, never a free or finished seat.
func TestAgentBeadRetirePoolSeatPinError(t *testing.T) {
	t.Parallel()
	readErr := errors.New("intent record unreadable")
	reads := seatReadsOverWork("")
	reads.seatFields = func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) {
		return nil, readErr
	}
	state, err := poolPolecatSeatStateWith(t.TempDir(), "gastown", "ember", reads)
	if !errors.Is(err, readErr) {
		t.Fatalf("state = %+v, err = %v, want the seatFields read's error", state, err)
	}
}

// TestPoolSeatStateSpawningInsideGraceIsWorking: a slung seat with no session
// reads WORKING inside its spawn grace, as gt polecat list reads it, and only
// after the grace reads the needs-recovery its hooked work earns (gt-0h27vq).
func TestPoolSeatStateSpawningInsideGraceIsWorking(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	const work = "gt-spawning-work"
	// The seat was slung: its record names the open work, and no session is up.
	if _, err := intent.Update(town, intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}, func(r *intent.Record) error {
		r.SlungBead = work
		return nil
	}); err != nil {
		t.Fatalf("writing the intent record: %v", err)
	}
	// seatReads is the recorded seat's read with the spawn-grace seam set.
	seatReads := func(spawning func(string, string, string) bool) poolSeatReads {
		reads := seatReadOverTown(nil, work)
		reads.show = func(_ beads.Client, id string) (*beads.Issue, error) {
			return &beads.Issue{ID: id, Status: string(beads.StatusOpen)}, nil
		}
		reads.spawning = spawning
		return reads
	}
	tests := []struct {
		name        string
		spawning    func(string, string, string) bool
		wantVerdict string
		wantClass   string
	}{
		{"inside the grace", func(string, string, string) bool { return true }, polecat.WorkstateVerdictWorking, deadClassWorking},
		{"past the grace", func(string, string, string) bool { return false }, polecat.WorkstateVerdictNeedsRecovery, deadClassNeedsRecovery},
		{"nil seam", nil, polecat.WorkstateVerdictNeedsRecovery, deadClassNeedsRecovery},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state, err := poolPolecatSeatStateWith(town, "gastown", "ember", seatReads(tc.spawning))
			if err != nil {
				t.Fatalf("poolPolecatSeatStateWith: %v", err)
			}
			if got := state.DeadDisposition.Verdict; got != tc.wantVerdict {
				t.Errorf("DeadDisposition.Verdict = %q, want %q (%+v)", got, tc.wantVerdict, state.DeadDisposition)
			}
			if got := deadSeatClass(state); got != tc.wantClass {
				t.Errorf("deadSeatClass = %q, want %q", got, tc.wantClass)
			}
		})
	}
}

// TestPoolSeatSpawningFromIntentRecord drives the production spawning seam
// (poolSeatSpawning) as the seat read is given it: a seat slung inside the
// town's spawn grace reads spawning, and one slung before the grace does not.
// The grace is dated from the intent record's sling time, the clock gt polecat
// list reads, so the pool and the list agree on a seat whose session is not up
// yet (gt-0h27vq). Each row slings far enough inside or outside the town
// default window that a few minutes of test runtime cannot move it across.
func TestPoolSeatSpawningFromIntentRecord(t *testing.T) {
	t.Parallel()
	const work = "gt-spawning-work"
	tests := []struct {
		name        string
		slungAgo    time.Duration
		wantVerdict string
		wantClass   string
	}{
		{"inside the grace", time.Second, polecat.WorkstateVerdictWorking, deadClassWorking},
		{"past the grace", time.Hour, polecat.WorkstateVerdictNeedsRecovery, deadClassNeedsRecovery},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			if _, err := intent.Update(town, intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}, func(r *intent.Record) error {
				r.SlungBead = work
				r.SlungAt = time.Now().Add(-tc.slungAgo)
				return nil
			}); err != nil {
				t.Fatalf("writing the intent record: %v", err)
			}
			// poolSeatReadsForTown is the production read, seam included: only
			// the beads lookups are stubbed, so a dropped spawning wiring
			// leaves the seat idle and the inside row red.
			reads := poolSeatReadsForTown(town)
			reads.assigned = func(assignedIssueLookup, string, string) polecatActiveWorkEvidence {
				return polecatActiveWorkEvidence{}
			}
			reads.show = func(_ beads.Client, id string) (*beads.Issue, error) {
				return &beads.Issue{ID: id, Status: string(beads.StatusOpen)}, nil
			}
			state, err := poolPolecatSeatStateWith(town, "gastown", "ember", reads)
			if err != nil {
				t.Fatalf("poolPolecatSeatStateWith: %v", err)
			}
			if got := state.DeadDisposition.Verdict; got != tc.wantVerdict {
				t.Errorf("DeadDisposition.Verdict = %q, want %q (%+v)", got, tc.wantVerdict, state.DeadDisposition)
			}
			if got := deadSeatClass(state); got != tc.wantClass {
				t.Errorf("deadSeatClass = %q, want %q", got, tc.wantClass)
			}
		})
	}
}

// TestPoolSeatSpawningWithoutTown: a town root that names no town builds the
// no-grace zero value, so a seat read never dates a grace by reading a record
// at a relative path (gt-0h27vq).
func TestPoolSeatSpawningWithoutTown(t *testing.T) {
	t.Parallel()
	if poolSeatSpawning("") != nil {
		t.Fatal("poolSeatSpawning(\"\") is non-nil, want the no-grace zero value")
	}
}
