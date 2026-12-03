package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/testutil/seatrecord"
)

// recordLivenessManager is the seat question's manager over a temp town whose agent beads are read from store.
func recordLivenessManager(t *testing.T, store polecat.Store) (*polecat.Manager, string) {
	town := t.TempDir()
	r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
	return polecat.NewManagerWithStore(r, nil, nil, townRegistry(), store), town
}

// livenessRecordStory fails unless the probe is asked about want, whose sandbox is gone.
func livenessRecordStory(t *testing.T, store polecat.Store, f seatrecord.Fields, want string) {
	mgr, town := recordLivenessManager(t, store)
	seatrecord.Write(t, town, "gastown", livenessPolecat, f)
	probe := func(got, _ string) (polecat.LiveGitState, bool) {
		if got != want {
			return polecat.LiveGitState{}, false
		}
		return polecat.SandboxSeatGitState("", false, nil, livenessSession), true
	}
	if livenessCounter(mgr, probe)(livenessPolecat) {
		t.Fatalf("seat counted live; want the probe asked about %q", want)
	}
}

// TestAgentBeadRetireLivenessRecordOutranksBead: the record's agent outranks the bead's.
func TestAgentBeadRetireLivenessRecordOutranksBead(t *testing.T) {
	t.Parallel()
	livenessRecordStory(t, livenessSeatStore(t, livenessAgent), seatrecord.Fields{AgentState: "done", HookBead: "gt-work", Agent: "claude-record"}, "claude-record")
}

// TestAgentBeadRetireLivenessRecordSilent: a record silent about the seat leaves the bead's agent in use.
func TestAgentBeadRetireLivenessRecordSilent(t *testing.T) {
	t.Parallel()
	livenessRecordStory(t, livenessSeatStore(t, livenessAgent), seatrecord.Fields{Agent: "claude-record"}, livenessAgent)
}

// TestAgentBeadRetireLivenessRecordNoBead: a record's sandbox agent with no agent bead does not count once gone.
func TestAgentBeadRetireLivenessRecordNoBead(t *testing.T) {
	t.Parallel()
	livenessRecordStory(t, newLivenessStore(), seatrecord.Fields{AgentState: "done", HookBead: "gt-work", Agent: livenessAgent}, livenessAgent)
}

// TestAgentBeadRetireLivenessRecordBeadError: a failed bead read does not hide a record that answers.
func TestAgentBeadRetireLivenessRecordBeadError(t *testing.T) {
	t.Parallel()
	store := newLivenessStore()
	store.FailWith("show", errors.New("bd unavailable"))
	livenessRecordStory(t, store, seatrecord.Fields{AgentState: "done", HookBead: "gt-work", Agent: livenessAgent}, livenessAgent)
}

// TestAgentBeadRetireLivenessNoRecordNoBead: a seat with no record and no readable bead still counts.
func TestAgentBeadRetireLivenessNoRecordNoBead(t *testing.T) {
	t.Parallel()
	failing := newLivenessStore()
	failing.FailWith("show", errors.New("bd unavailable"))
	for _, store := range []*livenessStore{newLivenessStore(), failing} {
		mgr, _ := recordLivenessManager(t, store)
		if !livenessCounter(mgr, livenessSandboxProbe(false, nil))(livenessPolecat) {
			t.Fatal("a seat with no record and no readable bead must count")
		}
	}
}

// TestAgentBeadRetireLivenessRecordUnreadable: an unreadable record counts the seat, and the probe is not asked.
func TestAgentBeadRetireLivenessRecordUnreadable(t *testing.T) {
	t.Parallel()
	mgr, town := recordLivenessManager(t, livenessSeatStore(t, livenessAgent))
	seatrecord.Write(t, town, "gastown", livenessPolecat, seatrecord.Fields{}) // creates the record's directory
	path := intent.Seat{Rig: "gastown", Role: "polecat", Name: livenessPolecat}.Path(town)
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := intent.ReadPath(path); err == nil {
		t.Fatalf("the record at %s parsed; the row needs one that cannot be read", path)
	}
	probe := func(string, string) (polecat.LiveGitState, bool) {
		t.Error("probe asked about a seat whose record cannot be read")
		return polecat.LiveGitState{}, false
	}
	if !livenessCounter(mgr, probe)(livenessPolecat) {
		t.Fatal("an unreadable record must count the seat")
	}
}
