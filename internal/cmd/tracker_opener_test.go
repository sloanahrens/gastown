package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/trackerclient"
)

// trackerOpenerTown writes a route table under a new town root and returns it.
func trackerOpenerTown(t *testing.T, routes ...beads.Route) string {
	t.Helper()
	root := t.TempDir()
	if err := beads.WriteRoutes(filepath.Join(root, ".beads"), routes); err != nil {
		t.Fatal(err)
	}
	return root
}

// trackerOpenerEnv is a getenv over kv; a name kv does not set reads as "".
func trackerOpenerEnv(kv map[string]string) func(string) string {
	return func(k string) string { return kv[k] }
}

var trackerOpenerGoodEnv = map[string]string{"TRACKER_URL": "http://127.0.0.1:7433", "TRACKER_TOKEN": "trk_x"}

var trackerOpenerTrackerRoute = beads.Route{Prefix: "al-", Path: "agentlab/mayor/rig", Backend: beads.BackendTracker}

func TestTrackerOpenerOpensTheTrackerClientForATrackerRoute(t *testing.T) {
	t.Parallel()
	root := trackerOpenerTown(t, trackerOpenerTrackerRoute)
	open := newTrackerOpener(trackerOpenerEnv(trackerOpenerGoodEnv))
	st, err := open(root, filepath.Join(root, "agentlab/mayor/rig/.beads"))
	if err != nil {
		t.Fatalf("opening a tracker rig with a URL and a token: %v", err)
	}
	if _, ok := st.(*trackerclient.Client); !ok {
		t.Fatalf("opened %T, want *trackerclient.Client", st)
	}
}

// The town root and the beads directory may both be reached through a symlink:
// backend.Open resolves both before it matches the route, so the rig still
// opens on the tracker.
func TestTrackerOpenerReachesTheTrackerThroughASymlinkedTownRoot(t *testing.T) {
	t.Parallel()
	target := trackerOpenerTown(t, trackerOpenerTrackerRoute)
	link := filepath.Join(t.TempDir(), "town")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	open := newTrackerOpener(trackerOpenerEnv(trackerOpenerGoodEnv))
	for name, beadsDir := range map[string]string{
		"the beads directory through the link": filepath.Join(link, "agentlab/mayor/rig/.beads"),
		"the beads directory as resolved":      filepath.Join(target, "agentlab/mayor/rig/.beads"),
	} {
		st, err := open(link, beadsDir)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if _, ok := st.(*trackerclient.Client); !ok {
			t.Errorf("%s: opened %T, want *trackerclient.Client", name, st)
		}
	}
}

// A tracker rig with no URL, or no token, is that call's error, and no store
// is returned with it.
func TestTrackerOpenerRefusesATrackerRigWithoutItsSettings(t *testing.T) {
	t.Parallel()
	root := trackerOpenerTown(t, trackerOpenerTrackerRoute)
	dir := filepath.Join(root, "agentlab/mayor/rig/.beads")
	for name, env := range map[string]map[string]string{
		"no token":    {"TRACKER_URL": "http://127.0.0.1:7433"},
		"no URL":      {"TRACKER_TOKEN": "trk_x"},
		"no settings": nil,
	} {
		st, err := newTrackerOpener(trackerOpenerEnv(env))(root, dir)
		if err == nil {
			t.Errorf("%s: opened a tracker rig, want an error", name)
		}
		if st != nil {
			t.Errorf("%s: returned %T with the error, want no store", name, st)
		}
	}
}

// backend.Open answers a Dolt store for a directory it does not route to the
// tracker. The opener refuses it even with a full tracker configuration, so a
// Dolt store is never used as the tracker.
func TestTrackerOpenerRefusesAStoreThatIsNotTheTrackerClient(t *testing.T) {
	t.Parallel()
	root := trackerOpenerTown(t,
		beads.Route{Prefix: "gt-", Path: "gastown/mayor/rig"},
		beads.Route{Prefix: "dl-", Path: "dolt/mayor/rig", Backend: beads.BackendDolt},
	)
	open := newTrackerOpener(trackerOpenerEnv(trackerOpenerGoodEnv))
	for name, dir := range map[string]string{
		"a route with no backend":   filepath.Join(root, "gastown/mayor/rig/.beads"),
		"a route naming dolt":       filepath.Join(root, "dolt/mayor/rig/.beads"),
		"a directory with no route": filepath.Join(root, "elsewhere/.beads"),
	} {
		st, err := open(root, dir)
		if err == nil {
			t.Errorf("%s: opened %T, want an error", name, st)
		}
		if st != nil {
			t.Errorf("%s: returned %T with the error, want no store", name, st)
		}
	}
}

// If registerTrackerOpener stops calling register, got stays nil and the test fails.
func TestTrackerOpenerRegistrationInstallsTheOpenerOnTheEnvironment(t *testing.T) {
	t.Parallel()
	var got beads.TrackerOpener
	registerTrackerOpener(func(open beads.TrackerOpener) { got = open }, trackerOpenerEnv(trackerOpenerGoodEnv))
	root := trackerOpenerTown(t, trackerOpenerTrackerRoute)
	if got == nil {
		t.Fatal("no opener was registered")
	}
	if st, err := got(root, filepath.Join(root, "agentlab/mayor/rig/.beads")); err != nil {
		t.Fatalf("registered opener on a tracker rig: %v", err)
	} else if _, ok := st.(*trackerclient.Client); !ok {
		t.Fatalf("registered opener opened %T, want *trackerclient.Client", st)
	}
}
