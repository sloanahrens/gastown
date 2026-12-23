package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/backend"
)

type landingStoreFake struct{ backend.Store }

const landingStoreTrackerRoute = `{"prefix":"gt-","path":"gastown/mayor/rig","backend":"tracker"}` + "\n"

func landingStoreTown(t *testing.T, routes string) string {
	town := t.TempDir()
	if err := os.MkdirAll(filepath.Join(town, ".beads"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(town, ".beads", beads.RoutesFileName), []byte(routes), 0o644); err != nil {
		t.Fatal(err)
	}
	return town
}

func TestLandingBeadStore_RouteChoosesStore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, routes, rig string
		onTracker         bool
	}{
		{"tracker", landingStoreTrackerRoute, "gastown", true},
		{"dolt", `{"prefix":"bd-","path":"beads/mayor/rig"}` + "\n", "beads", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := landingStoreTown(t, tc.routes)
			rigPath := filepath.Join(town, tc.rig, "mayor", "rig")
			want := &landingStoreFake{}
			var dirs []string
			open := func(_, beadsDir string, _ backend.Config) (backend.Store, error) {
				dirs = append(dirs, beadsDir)
				return want, nil
			}
			got, err := LandingBeadStore(town, tc.rig, rigPath, func(string) string { return "" }, open)
			if err != nil {
				t.Fatalf("LandingBeadStore: %v", err)
			}
			if !tc.onTracker {
				if _, ok := got.(*beads.Beads); !ok || len(dirs) != 0 {
					t.Errorf("Dolt rig: got %T, open calls %q; want *beads.Beads and no open call", got, dirs)
				}
				return
			}
			if got != want || len(dirs) != 1 || dirs[0] != filepath.Join(rigPath, ".beads") {
				t.Errorf("tracker rig: got %T, open calls %q; want the open store, one call with the rig's beads dir", got, dirs)
			}
		})
	}
}

func TestLandingBeadStore_TrackerOpenErrorNamesRigWithNoStore(t *testing.T) {
	t.Parallel()
	town := landingStoreTown(t, landingStoreTrackerRoute)
	openErr := errors.New("tracker unreachable")
	open := func(string, string, backend.Config) (backend.Store, error) { return nil, openErr }
	got, err := LandingBeadStore(town, "gastown", filepath.Join(town, "gastown", "mayor", "rig"), func(string) string { return "" }, open)
	if !errors.Is(err, openErr) || !strings.Contains(err.Error(), "gastown") || got != nil {
		t.Fatalf("LandingBeadStore = (%T, %v), want %v wrapped, naming gastown, and no store", got, err, openErr)
	}
}

func TestLandingBeadStore_UnreadableRouteTableIsError(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	// The route table is a directory, so it cannot be read.
	if err := os.MkdirAll(filepath.Join(town, ".beads", beads.RoutesFileName), 0o755); err != nil {
		t.Fatal(err)
	}
	open := func(string, string, backend.Config) (backend.Store, error) {
		t.Error("open called with an unreadable route table")
		return &landingStoreFake{}, nil
	}
	got, err := LandingBeadStore(town, "gastown", filepath.Join(town, "gastown", "mayor", "rig"), func(string) string { return "" }, open)
	if err == nil || got != nil {
		t.Errorf("LandingBeadStore = (%T, %v), want no store and an error", got, err)
	}
}
