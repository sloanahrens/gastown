package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/testutil/seatrecord"
)

const (
	livenessPolecat = "ember"
	livenessAgent   = "deepseek-flash-sandbox"
	livenessSession = "gt-gastown-p-ember"
)

// livenessStore completes polecat.Store for a manager the seat question drives:
// the question reads the seat's intent record alone, so the store is never read.
type livenessStore struct {
	*beadsfake.Fake
}

func newLivenessStore() *livenessStore {
	return &livenessStore{Fake: beadsfake.New()}
}

// RecordReassignment and FindMRForBranchAny complete polecat.Store.
func (s *livenessStore) RecordReassignment(string, string, string, string, []string) error {
	return nil
}

func (s *livenessStore) FindMRForBranchAny(string) (*beads.Issue, error) { return nil, nil }

// livenessTown is a polecat Manager over a temp town, with no tmux or git, and
// the town root the manager computes: where the seat's intent record lives.
func livenessTown(t *testing.T) (*polecat.Manager, string) {
	t.Helper()
	town := t.TempDir()
	r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
	return polecat.NewManagerWithStore(r, nil, nil, townRegistry(), newLivenessStore()), town
}

// livenessSeatManager returns a manager whose seat's intent record names agent.
func livenessSeatManager(t *testing.T, agent string) *polecat.Manager {
	t.Helper()
	mgr, town := livenessTown(t)
	seatrecord.Write(t, town, "gastown", livenessPolecat, seatrecord.Fields{AgentState: "done", HookBead: "gt-work", Agent: agent})
	return mgr
}

// livenessUnreadableManager returns a manager whose seat's record cannot be read.
func livenessUnreadableManager(t *testing.T) *polecat.Manager {
	t.Helper()
	mgr, town := livenessTown(t)
	seatrecord.Write(t, town, "gastown", livenessPolecat, seatrecord.Fields{}) // creates the record's directory
	path := intent.Seat{Rig: "gastown", Role: "polecat", Name: livenessPolecat}.Path(town)
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := intent.ReadPath(path); err == nil {
		t.Fatalf("the record at %s parsed; the fixture needs one that cannot be read", path)
	}
	return mgr
}

// livenessCounter builds the cap's seat question over mgr and the given probe.
func livenessCounter(mgr *polecat.Manager, probe sandboxSeatProbe) liveSeatCounter {
	return newLiveSeatCounter(mgr, func(string) string { return livenessSession }, probe)
}

// livenessHostProbe answers as the probe does for a tmux seat.
func livenessHostProbe(string, string) (polecat.LiveGitState, bool) {
	return polecat.LiveGitState{}, false
}

// livenessSandboxProbe answers as the probe does for a sandbox seat the gateway
// answered exists for: true is a running sandbox, false a gone one, and an
// error a gateway that did not answer.
func livenessSandboxProbe(exists bool, existsErr error) sandboxSeatProbe {
	return func(string, string) (polecat.LiveGitState, bool) {
		return polecat.SandboxSeatGitState("", exists, existsErr, livenessSession), true
	}
}

// TestPolecatSeatLiveness: the cap counts a polecat directory unless every read
// agrees it is a sandbox seat whose sandbox is gone. Each row is one fact.
func TestPolecatSeatLiveness(t *testing.T) {
	t.Parallel()
	noRecord, _ := livenessTown(t)

	tests := []struct {
		name  string
		mgr   *polecat.Manager
		probe sandboxSeatProbe
		want  bool
	}{
		{"host seat counts", livenessSeatManager(t, "deepseek-flash"), livenessHostProbe, true},
		{"sandbox seat whose sandbox exists counts", livenessSeatManager(t, livenessAgent), livenessSandboxProbe(true, nil), true},
		{"sandbox seat whose sandbox is gone does not count", livenessSeatManager(t, livenessAgent), livenessSandboxProbe(false, nil), false},
		{"gateway error counts", livenessSeatManager(t, livenessAgent), livenessSandboxProbe(false, errors.New("gateway down")), true},
		{"unreadable record counts", livenessUnreadableManager(t), livenessSandboxProbe(false, nil), true},
		{"no record counts", noRecord, livenessSandboxProbe(false, nil), true},
		{"no probe counts", livenessSeatManager(t, livenessAgent), nil, true},
		{"no manager counts", nil, livenessSandboxProbe(false, nil), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := livenessCounter(tt.mgr, tt.probe)(livenessPolecat); got != tt.want {
				t.Errorf("live seat = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestPolecatSeatLivenessAsksForTheSeat: the probe is asked about the agent the
// record names and the seat's session, which is also its sandbox's name.
func TestPolecatSeatLivenessAsksForTheSeat(t *testing.T) {
	t.Parallel()
	var gotAgent, gotSession string
	probe := func(agent, sessionName string) (polecat.LiveGitState, bool) {
		gotAgent, gotSession = agent, sessionName
		return polecat.SandboxSeatGitState("", false, nil, sessionName), true
	}

	livenessCounter(livenessSeatManager(t, livenessAgent), probe)(livenessPolecat)

	if gotAgent != livenessAgent {
		t.Errorf("probe agent = %q, want the record's %q", gotAgent, livenessAgent)
	}
	if gotSession != livenessSession {
		t.Errorf("probe session = %q, want %q", gotSession, livenessSession)
	}
}
