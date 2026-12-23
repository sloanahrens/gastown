package daemon

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/backend"
	"github.com/steveyegge/gastown/internal/landworker"
)

// wireDaemon is a Forgejo-landing daemon over town, whose gastown rig has the
// config and rigs file a worker build reads.
func wireDaemon(t *testing.T, town string) *Daemon {
	t.Helper()
	promoteRigConfig(t, town, "gastown", filepath.Join(t.TempDir(), "promote-gastown.key"))
	writeRigsJSON(t, town, []string{"gastown"})
	return newForgejoPromoteDaemon(t, town, "")
}

// TestLandingWorkerStoreWire_TrackerRigOpensTrackerStore: a rig routed to the
// tracker gets a worker whose beads are the store the opener built, opened once
// at the rig's beads dir (gt-oraj3).
func TestLandingWorkerStoreWire_TrackerRigOpensTrackerStore(t *testing.T) {
	t.Parallel()
	town := landingStoreTown(t, landingStoreTrackerRoute)
	d := wireDaemon(t, town)
	want := &landingStoreFake{}
	var dirs []string
	d.landingBeadOpen = func(_, beadsDir string, _ backend.Config) (backend.Store, error) {
		dirs = append(dirs, beadsDir)
		return want, nil
	}
	w, err := d.newRigLandingWorker("gastown")
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}
	if wantDir := beads.ResolveBeadsDir(filepath.Join(town, "gastown")); len(dirs) != 1 || dirs[0] != wantDir {
		t.Errorf("open calls %q; want one call at %s", dirs, wantDir)
	}
	if rb, ok := w.Beads.(landworker.RetryBeads); !ok || rb.Inner != want {
		t.Errorf("worker beads = %T; want RetryBeads over the opened tracker store", w.Beads)
	}
}

// TestLandingWorkerStoreWire_DoltRigKeepsBdStore: a town with no route table
// is on Dolt, so the worker reads through bd and the opener is never called.
func TestLandingWorkerStoreWire_DoltRigKeepsBdStore(t *testing.T) {
	t.Parallel()
	d := wireDaemon(t, t.TempDir())
	d.landingBeadOpen = func(string, string, backend.Config) (backend.Store, error) {
		t.Error("the opener was called for a Dolt rig")
		return &landingStoreFake{}, nil
	}
	w, err := d.newRigLandingWorker("gastown")
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}
	if rb, ok := w.Beads.(landworker.RetryBeads); !ok {
		t.Errorf("worker beads = %T; want RetryBeads", w.Beads)
	} else if _, ok := rb.Inner.(*beads.Beads); !ok {
		t.Errorf("worker beads inner = %T; want the bd store", rb.Inner)
	}
}

// TestLandingWorkerStoreWire_OpenErrorBuildsNoWorker: a tracker rig whose store
// does not open gets an error naming the rig and no worker, never a bd fallback.
func TestLandingWorkerStoreWire_OpenErrorBuildsNoWorker(t *testing.T) {
	t.Parallel()
	d := wireDaemon(t, landingStoreTown(t, landingStoreTrackerRoute))
	openErr := errors.New("tracker unreachable")
	d.landingBeadOpen = func(string, string, backend.Config) (backend.Store, error) { return nil, openErr }
	w, err := d.newRigLandingWorker("gastown")
	if !errors.Is(err, openErr) || !strings.Contains(err.Error(), "gastown") || w != nil {
		t.Fatalf("newRigLandingWorker: worker built %t, err %v; want no worker and an error naming gastown that wraps the open error", w != nil, err)
	}
}
