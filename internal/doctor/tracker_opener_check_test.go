package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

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
	res := NewTrackerOpenerCheck().Run(&CheckContext{TownRoot: trackerTown(t)})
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
