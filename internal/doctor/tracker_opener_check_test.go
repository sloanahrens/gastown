package doctor

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// stubTrackerStore is the store the success rows return; its methods are never called.
type stubTrackerStore struct{ beads.TrackerStore }

// fakeTrackerOpen refuses the failing beads dir and opens the rest; it records each dir asked for.
func fakeTrackerOpen(failing string, asked *[]string) beads.TrackerOpener {
	return func(_, beadsDir string) (beads.TrackerStore, error) {
		*asked = append(*asked, beadsDir)
		if beadsDir == failing {
			return nil, errors.New("tracker refused the open")
		}
		return stubTrackerStore{}, nil
	}
}

// An opener that returns no store and no error has not opened the rig: an error naming its path.
func TestTrackerOpenerCheckNilStoreIsError(t *testing.T) {
	t.Parallel()
	c := NewTrackerOpenerCheck()
	c.open = func(_, _ string) (beads.TrackerStore, error) { return nil, nil }

	res := c.Run(&CheckContext{TownRoot: trackerTown(t)})
	if res.Status != StatusError || !strings.Contains(res.Message, "trackerrig: tracker opener returned no store") {
		t.Fatalf("status = %v (%s), want ERROR naming trackerrig", res.Status, res.Message)
	}
}

// With no open set and no opener registered, the default opener's error names the rig.
func TestTrackerOpenerCheckDefaultOpenerNoneRegistered(t *testing.T) {
	t.Parallel()
	res := NewTrackerOpenerCheck().Run(&CheckContext{TownRoot: trackerTown(t)})
	if res.Status != StatusError || !strings.Contains(res.Message, "trackerrig: no tracker opener is registered") {
		t.Fatalf("status = %v (%s), want ERROR naming trackerrig", res.Status, res.Message)
	}
}

// A rig whose .beads/redirect points elsewhere is opened at the redirect target, not its own .beads.
func TestTrackerOpenerCheckOpensRedirectTarget(t *testing.T) {
	t.Parallel()
	town := writeTownRoutes(t, `{"prefix":"ra-","path":"rigA","backend":"tracker"}`+"\n"+
		`{"prefix":"rb-","path":"rigB","backend":"tracker"}`+"\n")
	if err := os.MkdirAll(filepath.Join(town, "rigA", ".beads"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(town, "rigA", ".beads", "redirect"), []byte("../shared/.beads\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var asked []string
	c := NewTrackerOpenerCheck()
	c.open = fakeTrackerOpen("", &asked)

	res := c.Run(&CheckContext{TownRoot: town})

	slices.Sort(asked)
	want := []string{filepath.Join(town, "rigB", ".beads"), filepath.Join(town, "shared", ".beads")}
	if !slices.Equal(asked, want) || res.Status != StatusOK {
		t.Fatalf("status = %v (%s), opened %v, want OK and opened %v", res.Status, res.Message, asked, want)
	}
}

// A town with no tracker route is skipped, never OK.
func TestTrackerOpenerCheckSkippedWithoutTrackerRoute(t *testing.T) {
	t.Parallel()
	town := writeTownRoutes(t, `{"prefix":"dl-","path":"doltrig"}`+"\n")

	res := NewTrackerOpenerCheck().Run(&CheckContext{TownRoot: town})
	if res.Status != StatusSkipped || res.Message != "no tracker-route rigs" {
		t.Fatalf("status = %v (%s), want SKIPPED", res.Status, res.Message)
	}
}

// A tracker route is OK, and the result names its path.
func TestTrackerOpenerCheckNamesTrackerRoute(t *testing.T) {
	t.Parallel()
	c := NewTrackerOpenerCheck()
	c.open = fakeTrackerOpen("", new([]string))
	res := c.Run(&CheckContext{TownRoot: trackerTown(t)})
	if res.Status != StatusOK || !strings.Contains(res.Message, "trackerrig") {
		t.Fatalf("status = %v (%s), want OK naming trackerrig", res.Status, res.Message)
	}
}

// An unreadable routes file is an error, not a skip: a directory where the
// routes file belongs cannot be read as one.
func TestTrackerOpenerCheckUnreadableRoutesIsError(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := os.MkdirAll(filepath.Join(town, ".beads", beads.RoutesFileName), 0o755); err != nil {
		t.Fatal(err)
	}
	res := NewTrackerOpenerCheck().Run(&CheckContext{TownRoot: town})
	if res.Status != StatusError {
		t.Fatalf("status = %v (%s), want ERROR", res.Status, res.Message)
	}
}

// The check opens each tracker-route rig's store: OK when all open, else an error naming the failing path.
func TestTrackerOpenerCheckOpensEachTrackerRig(t *testing.T) {
	t.Parallel()
	for _, failing := range []string{"", "rigB"} {
		t.Run("failing="+failing, func(t *testing.T) {
			t.Parallel()
			town := writeTownRoutes(t, `{"prefix":"ra-","path":"rigA","backend":"tracker"}`+"\n"+
				`{"prefix":"rb-","path":"rigB","backend":"tracker"}`+"\n")
			var asked []string
			c := NewTrackerOpenerCheck()
			c.open = fakeTrackerOpen(filepath.Join(town, failing, ".beads"), &asked)

			res := c.Run(&CheckContext{TownRoot: town})

			slices.Sort(asked)
			if want := []string{filepath.Join(town, "rigA", ".beads"), filepath.Join(town, "rigB", ".beads")}; !slices.Equal(asked, want) {
				t.Fatalf("opened %v, want %v", asked, want)
			}
			if failing == "" {
				if res.Status != StatusOK || !strings.Contains(res.Message, "rigA") || !strings.Contains(res.Message, "rigB") {
					t.Fatalf("status = %v (%s), want OK naming rigA and rigB", res.Status, res.Message)
				}
				return
			}
			if res.Status != StatusError || !strings.Contains(res.Message, failing+": tracker refused the open") || strings.Contains(res.Message, "rigA") {
				t.Fatalf("status = %v (%s), want ERROR naming only %s", res.Status, res.Message, failing)
			}
		})
	}
}
