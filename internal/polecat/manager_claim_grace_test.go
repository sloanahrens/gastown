package polecat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/rig"
)

// claimGraceNow is the fixed clock every claim-grace test reads.
var claimGraceNow = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// claimGraceManager is one idle seat with a fixed clock and a 5m spawn grace.
func claimGraceManager(t *testing.T, name string) (*Manager, *polecatDB) {
	t.Helper()
	rigPath := filepath.Join(t.TempDir(), "testrig")
	for _, dir := range []string{filepath.Join(rigPath, "polecats", name), filepath.Join(rigPath, "mayor", "rig")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	db := newPolecatDB()
	mgr := newTestManager(&rig.Rig{Name: "testrig", Path: rigPath}, nil, newFakeProbe(), db)
	mgr.spawnGraceWindow = 5 * time.Minute
	mgr.clock = clockwork.NewFakeClockAt(claimGraceNow)
	return mgr, db
}

// claimGraceWrite records name's claim on bead at at, as a sling does.
func claimGraceWrite(t *testing.T, mgr *Manager, name, bead string, at time.Time) {
	t.Helper()
	if err := intent.RecordClaim(mgr.townRoot, intentSeat(mgr.rig.Name, name), "sbx-flash", bead, "gt sling", at); err != nil {
		t.Fatalf("RecordClaim: %v", err)
	}
}

// claimGraceAgentBead seeds name's spawning agent bead claiming hookBead.
func claimGraceAgentBead(t *testing.T, mgr *Manager, db *polecatDB, name, hookBead string) {
	t.Helper()
	db.Seed(beads.Issue{
		ID: mgr.agentBeadID(name), Title: "agent", Labels: []string{"gt:agent"}, Status: "open",
		UpdatedAt: claimGraceNow.Add(-30 * time.Second).Format(time.RFC3339),
		Description: beads.FormatAgentDescription("agent", &beads.AgentFields{
			RoleType: "polecat", Rig: mgr.rig.Name, AgentState: "spawning", HookBead: hookBead, CleanupStatus: "clean",
		}),
	})
}

// claimGraceSeat loads name and fails unless it reads wantState on wantIssue.
func claimGraceSeat(t *testing.T, mgr *Manager, name string, wantState State, wantIssue string) *Polecat {
	t.Helper()
	p, err := mgr.loadFromBeads(name, nil)
	if err != nil {
		t.Fatalf("loadFromBeads: %v", err)
	}
	if p.State != wantState || p.Issue != wantIssue {
		t.Fatalf("seat = state %q issue %q, want %q on %q", p.State, p.Issue, wantState, wantIssue)
	}
	return p
}

// TestManagerClaimGraceRace: with no agent bead, a second sling finds the record claim.
func TestManagerClaimGraceRace(t *testing.T) {
	t.Parallel()
	mgr, _ := claimGraceManager(t, "basalt")
	claimGraceWrite(t, mgr, "basalt", "gt-first", claimGraceNow)
	if p := claimGraceSeat(t, mgr, "basalt", StateSpawning, "gt-first"); p.State.IsReuseEligible() {
		t.Errorf("state %q is reuse-eligible; a second sling would take the seat", p.State)
	}
}

// TestManagerClaimGraceExpired: an open claim past the window is not spawning and claims nothing.
func TestManagerClaimGraceExpired(t *testing.T) {
	t.Parallel()
	mgr, _ := claimGraceManager(t, "basalt")
	claimGraceWrite(t, mgr, "basalt", "gt-first", claimGraceNow.Add(-mgr.spawnGraceWindow-time.Minute))
	claimGraceSeat(t, mgr, "basalt", StateIdle, "")
}

// TestAgentBeadRetireManagerIgnoresAgentBead: a spawning agent bead that claims a
// bead is no claim. With the record silent, absent or expired the seat reads idle
// with no issue, whatever the agent bead says (agent bead retirement, 2026-12-01).
func TestAgentBeadRetireManagerIgnoresAgentBead(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(*testing.T, *Manager)
	}{
		{"silent record", func(t *testing.T, m *Manager) {
			writeSeatRecord(t, m, "basalt", intent.Record{LastWorkBead: "gt-last"})
		}},
		{"no record", func(*testing.T, *Manager) {}},
		{"expired open sling", func(t *testing.T, m *Manager) {
			claimGraceWrite(t, m, "basalt", "gt-first", claimGraceNow.Add(-m.spawnGraceWindow-time.Minute))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mgr, db := claimGraceManager(t, "basalt")
			tc.setup(t, mgr)
			claimGraceAgentBead(t, mgr, db, "basalt", "gt-bead-claim")
			claimGraceSeat(t, mgr, "basalt", StateIdle, "")
		})
	}
}

// TestManagerClaimGraceUnreadable: an unreadable record fails naming the seat.
func TestManagerClaimGraceUnreadable(t *testing.T) {
	t.Parallel()
	mgr, _ := claimGraceManager(t, "basalt")
	seat := intentSeat(mgr.rig.Name, "basalt")
	writeUnparseable(t, seat.Path(mgr.townRoot))
	if _, err := mgr.loadFromBeads("basalt", nil); err == nil || !strings.Contains(err.Error(), seat.String()) {
		t.Fatalf("loadFromBeads error = %v, want an error naming seat %s", err, seat)
	}
}
