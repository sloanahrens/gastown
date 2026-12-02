package polecat

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
)

// TestManagerLoadRecordWorking: a seat whose work is recorded only in its
// intent record loads as working on the hooked bead the record names. The bead
// is a wisp, which the hooked-bead list skips, so the record is the only source.
func TestManagerLoadRecordWorking(t *testing.T) {
	t.Parallel()
	mgr, _, bd, _, _ := canonicalWithPolecats(t, true, "toast")
	bd.forgetAgent(mgr.agentBeadID("toast"))
	bd.Seed(beads.Issue{ID: "gt-work", Title: "work", Status: beads.StatusHooked, Assignee: mgr.assigneeID("toast"), Ephemeral: true})
	writeSeatRecord(t, mgr, "toast", intent.Record{TurnState: "working", WorkBead: "gt-work"})
	p, err := mgr.Get("toast")
	if err != nil {
		t.Fatalf("Get(toast): %v", err)
	}
	if p.State != StateWorking || p.Issue != "gt-work" {
		t.Fatalf("seat = %s on %q, want %s on gt-work", p.State, p.Issue, StateWorking)
	}
}

// TestManagerLoadRecordDone: a done seat recorded only in its intent record
// loads as done, not idle.
func TestManagerLoadRecordDone(t *testing.T) {
	t.Parallel()
	mgr, _, bd, _, _ := canonicalWithPolecats(t, true, "toast")
	bd.forgetAgent(mgr.agentBeadID("toast"))
	writeSeatRecord(t, mgr, "toast", intent.Record{TurnState: "done"})
	p, err := mgr.Get("toast")
	if err != nil {
		t.Fatalf("Get(toast): %v", err)
	}
	if p.State != StateDone {
		t.Fatalf("state = %s, want %s", p.State, StateDone)
	}
}

// TestManagerLoadRecordUnreadable: a record that cannot be read is an error,
// never an idle seat.
func TestManagerLoadRecordUnreadable(t *testing.T) {
	t.Parallel()
	mgr, _, _, _, _ := canonicalWithPolecats(t, true, "toast")
	writeUnparseable(t, intentSeat(mgr.rig.Name, "toast").Path(mgr.townRoot))
	if p, err := mgr.Get("toast"); err == nil || p != nil {
		t.Fatalf("Get(toast) = %+v, %v, want an error and no seat", p, err)
	}
	if polecats, err := mgr.List(); err == nil || !strings.Contains(err.Error(), "reading seat facts") || polecats != nil {
		t.Fatalf("List() = %+v, %v, want no listing and an error naming reading seat facts", polecats, err)
	}
}

// TestManagerLoadRecordBeadFallbackAndPrecedence: a silent record leaves the
// done state to the agent bead, and a record that answers done beats a bead
// still saying working.
func TestManagerLoadRecordBeadFallbackAndPrecedence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		bead   string
		record *intent.Record
	}{
		{"silent record falls back to the bead's done", "done", nil},
		{"the record's done beats the bead's working", "working", &intent.Record{TurnState: "done"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mgr, _, bd, _, _ := canonicalWithPolecats(t, true, "toast")
			bd.setAgent(t, mgr.agentBeadID("toast"), func(f *beads.AgentFields) { f.AgentState = tc.bead })
			if tc.record != nil {
				writeSeatRecord(t, mgr, "toast", *tc.record)
			}
			if p, err := mgr.Get("toast"); err != nil || p.State != StateDone || p.Issue != "" {
				t.Fatalf("Get(toast) = %+v, %v, want done with no issue", p, err)
			}
		})
	}
}

// agentReadFails is the manager's agent-bead client with every read failing, as
// bd does when Dolt is unreachable.
type agentReadFails struct{ beads.Client }

func (agentReadFails) Show(string) (*beads.Issue, error) {
	return nil, errors.New("bd show: dolt unreachable")
}

// TestManagerLoadRecordBeadErrorIgnored: when the agent bead cannot be read,
// neither the record's hook nor its done state answers for the seat.
func TestManagerLoadRecordBeadErrorIgnored(t *testing.T) {
	t.Parallel()
	mgr, _, bd, _, _ := canonicalWithPolecats(t, true, "toast")
	mgr.agentBD = agentReadFails{mgr.agentBD}
	bd.Seed(beads.Issue{ID: "gt-work", Title: "work", Status: beads.StatusHooked, Assignee: mgr.assigneeID("toast"), Ephemeral: true})
	writeSeatRecord(t, mgr, "toast", intent.Record{TurnState: "done", WorkBead: "gt-work"})
	p, err := mgr.Get("toast")
	if err != nil {
		t.Fatalf("Get(toast): %v", err)
	}
	if p.State != StateIdle || p.Issue != "" {
		t.Fatalf("seat = %s on %q, want idle with no issue", p.State, p.Issue)
	}
}

// brokenWorktree removes p's .git, the structural damage a reclaim is for.
func brokenWorktree(t *testing.T, p *Polecat) {
	t.Helper()
	if err := os.Remove(filepath.Join(p.ClonePath, ".git")); err != nil {
		t.Fatalf("break worktree .git: %v", err)
	}
}

// TestManagerReclaimDoneSeat: a seat its record calls done with no issue is
// reclaimable, and a record naming a hook still refuses it.
func TestManagerReclaimDoneSeat(t *testing.T) {
	t.Parallel()
	t.Run("done with no issue reclaims", func(t *testing.T) {
		t.Parallel()
		mgr, _, _, added, _ := canonicalWithPolecats(t, true, "toast")
		mgr.tmux = newFakeProbe()
		writeSeatRecord(t, mgr, "toast", intent.Record{TurnState: "done"})
		brokenWorktree(t, added["toast"])
		if err := mgr.ReclaimBrokenIdlePolecat("toast"); err != nil {
			t.Fatalf("ReclaimBrokenIdlePolecat = %v, want the reclaim to proceed", err)
		}
		if _, err := os.Stat(mgr.polecatDir("toast")); !os.IsNotExist(err) {
			t.Fatalf("polecat dir still exists after reclaim, stat err=%v", err)
		}
	})
	t.Run("a record naming a hook refuses", func(t *testing.T) {
		t.Parallel()
		mgr, _, _, added, _ := canonicalWithPolecats(t, true, "toast")
		mgr.tmux = newFakeProbe()
		writeSeatRecord(t, mgr, "toast", intent.Record{WorkBead: "gt-work"})
		brokenWorktree(t, added["toast"])
		err := mgr.ReclaimBrokenIdlePolecat("toast")
		if err == nil || !strings.Contains(err.Error(), "hook_bead=gt-work") {
			t.Fatalf("ReclaimBrokenIdlePolecat = %v, want a hook_bead=gt-work refusal", err)
		}
		if _, statErr := os.Stat(mgr.polecatDir("toast")); statErr != nil {
			t.Fatalf("polecat dir should be preserved after the refusal: %v", statErr)
		}
	})
}
