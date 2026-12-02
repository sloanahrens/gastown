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

// claimGraceManager is one polecat seat with a fixed clock, a 5m spawn grace,
// an empty bead store and no session.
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

// claimGraceWrite records name's claim on gt-first at at, as a sling does.
func claimGraceWrite(t *testing.T, mgr *Manager, name string, at time.Time) {
	t.Helper()
	if err := intent.RecordClaim(mgr.townRoot, intentSeat(mgr.rig.Name, name), "sbx-flash", "gt-first", "gt sling", at); err != nil {
		t.Fatalf("RecordClaim: %v", err)
	}
}

// TestManagerClaimGraceRace: with no agent bead, a second sling finds the first
// sling's record claim and does not take the seat.
func TestManagerClaimGraceRace(t *testing.T) {
	t.Parallel()
	mgr, _ := claimGraceManager(t, "basalt")
	claimGraceWrite(t, mgr, "basalt", claimGraceNow)
	p, err := mgr.loadFromBeads("basalt", nil)
	if err != nil {
		t.Fatalf("loadFromBeads: %v", err)
	}
	if p.State != StateSpawning || p.Issue != "gt-first" {
		t.Fatalf("seat = state %q issue %q, want spawning on gt-first", p.State, p.Issue)
	}
	if p.State.IsReuseEligible() {
		t.Errorf("state %q is reuse-eligible; a second sling would take the seat", p.State)
	}
}

// TestManagerClaimGraceExpired: an open claim past the window with no session is
// not spawning and claims nothing.
func TestManagerClaimGraceExpired(t *testing.T) {
	t.Parallel()
	mgr, _ := claimGraceManager(t, "basalt")
	claimGraceWrite(t, mgr, "basalt", claimGraceNow.Add(-mgr.spawnGraceWindow-time.Minute))
	p, err := mgr.loadFromBeads("basalt", nil)
	if err != nil {
		t.Fatalf("loadFromBeads: %v", err)
	}
	if p.State == StateSpawning || p.Issue != "" {
		t.Fatalf("seat = state %q issue %q, want not spawning and no claim", p.State, p.Issue)
	}
}

// TestManagerClaimGraceSilent: a record that answers nothing leaves the agent
// bead to decide the claim.
func TestManagerClaimGraceSilent(t *testing.T) {
	t.Parallel()
	mgr, db := claimGraceManager(t, "basalt")
	writeSeatRecord(t, mgr, "basalt", intent.Record{LastWorkBead: "gt-last"})
	db.Seed(beads.Issue{
		ID: mgr.agentBeadID("basalt"), Title: "agent", Labels: []string{"gt:agent"}, Status: "open",
		UpdatedAt: time.Now().Add(-30 * time.Second).Format(time.RFC3339),
		Description: beads.FormatAgentDescription("agent", &beads.AgentFields{
			RoleType: "polecat", Rig: mgr.rig.Name, AgentState: "spawning", HookBead: "gt-bead-claim", CleanupStatus: "clean",
		}),
	})
	p, err := mgr.loadFromBeads("basalt", nil)
	if err != nil {
		t.Fatalf("loadFromBeads: %v", err)
	}
	if p.State != StateSpawning || p.Issue != "gt-bead-claim" {
		t.Fatalf("seat = state %q issue %q, want spawning on the bead's gt-bead-claim", p.State, p.Issue)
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
