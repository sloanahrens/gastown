package polecat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
)

// agentBeadShowRecorder records every Show the removal makes through the
// agent bead client, so a test can prove the agent bead was never read.
type agentBeadShowRecorder struct {
	beads.Client
	shown []string
}

func (c *agentBeadShowRecorder) Show(id string) (*beads.Issue, error) {
	c.shown = append(c.shown, id)
	return c.Client.Show(id)
}

// TestManagerOrphanRecordRefuses: a seat with an intent record is not a
// partial orphan, even when the record says nothing about its work, so the
// removal is refused and the directory stays (gt-bslz2s).
func TestManagerOrphanRecordRefuses(t *testing.T) {
	t.Parallel()
	mgr, _, _, _ := canonicalRig(t)
	mgr.tmux = newFakeProbe() // no session: the seat is not live
	if _, err := mgr.AddWithOptions("toast", AddOptions{}); err != nil {
		t.Fatalf("AddWithOptions: %v", err)
	}
	writeSeatRecord(t, mgr, "toast", intent.Record{})

	err := mgr.removePartialOrphanPolecatDir("toast", mgr.polecatDir("toast"))
	if err == nil || !strings.Contains(err.Error(), "intent_record") {
		t.Fatalf("removePartialOrphanPolecatDir error = %v, want it to name the intent record", err)
	}
	if _, statErr := os.Stat(mgr.polecatDir("toast")); statErr != nil {
		t.Fatalf("refused removal removed the directory: %v", statErr)
	}
}

// TestManagerOrphanRecordAbsent: a seat with no intent record, no live
// session and no assigned work is a partial orphan and is removed, without
// reading its agent bead (gt-bslz2s).
func TestManagerOrphanRecordAbsent(t *testing.T) {
	t.Parallel()
	mgr, _, _, _ := canonicalRig(t)
	mgr.tmux = newFakeProbe() // no session: the seat is not live
	if _, err := mgr.AddWithOptions("toast", AddOptions{}); err != nil {
		t.Fatalf("AddWithOptions: %v", err)
	}
	// AddWithOptions leaves an agent bead for toast. The removal must not read
	// it: what the seat was spawned as says nothing about whether it holds work.
	rec := &agentBeadShowRecorder{Client: mgr.agentBD}
	mgr.agentBD = rec

	if err := mgr.removePartialOrphanPolecatDir("toast", mgr.polecatDir("toast")); err != nil {
		t.Fatalf("removePartialOrphanPolecatDir: %v", err)
	}
	if _, statErr := os.Stat(mgr.polecatDir("toast")); !os.IsNotExist(statErr) {
		t.Fatalf("removal left the directory: stat error = %v", statErr)
	}
	if len(rec.shown) != 0 {
		t.Errorf("removal read the agent bead: %v", rec.shown)
	}
}

// TestManagerOrphanRecordError: an unreadable intent record is an error, never
// a free seat, and removes nothing (gt-bslz2s).
func TestManagerOrphanRecordError(t *testing.T) {
	t.Parallel()
	mgr, _, _, _ := canonicalRig(t)
	mgr.tmux = newFakeProbe() // no session: the seat is not live
	if _, err := mgr.AddWithOptions("toast", AddOptions{}); err != nil {
		t.Fatalf("AddWithOptions: %v", err)
	}
	path := intentSeat(mgr.rig.Name, "toast").Path(mgr.townRoot)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := mgr.removePartialOrphanPolecatDir("toast", mgr.polecatDir("toast"))
	if err == nil || !strings.Contains(err.Error(), "reading seat facts") {
		t.Fatalf("removePartialOrphanPolecatDir error = %v, want it to name the unreadable record", err)
	}
	if _, statErr := os.Stat(mgr.polecatDir("toast")); statErr != nil {
		t.Fatalf("failed removal removed the directory: %v", statErr)
	}
}
