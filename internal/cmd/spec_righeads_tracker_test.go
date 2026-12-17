package cmd

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beadsql"
)

// trackerRoutes puts beads on the tracker; undecidedRoutes names a backend that
// is neither dolt nor tracker.
const (
	trackerRoutes   = `{"prefix":"be-","path":"beads/mayor/rig","backend":"tracker"}` + "\n"
	undecidedRoutes = `{"prefix":"be-","path":"beads/mayor/rig","backend":"postgres"}` + "\n"
)

// writeRoutes writes town's route table as routes, or as a directory that cannot
// be read when unreadable is set.
func writeRoutes(t *testing.T, town, routes string, unreadable bool) {
	t.Helper()
	path := filepath.Join(town, ".beads", "routes.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var err error
	if unreadable {
		err = os.Mkdir(path, 0o755)
	} else if routes != "" {
		err = os.WriteFile(path, []byte(routes), 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// TestRigDatabasesLeavesOutTrackerAndUndecidedRigs: a rig on the tracker, a rig
// whose backend is undecided and every rig behind an unreadable route table are
// left out of the databases a head read names; a Dolt rig keeps its database.
func TestRigDatabasesLeavesOutTrackerAndUndecidedRigs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		routes     string
		unreadable bool
		want       map[string]string
	}{
		{"", false, map[string]string{"gastown": "gt", "beads": "be"}},
		{trackerRoutes, false, map[string]string{"gastown": "gt"}},
		{undecidedRoutes, false, map[string]string{"gastown": "gt"}},
		{"", true, map[string]string{}},
	} {
		town := quietWiringTown(t)
		writeRoutes(t, town, tc.routes, tc.unreadable)
		if got := rigDatabases(town, []string{"gastown", "beads"}); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("routes %q, unreadable %t: rigDatabases = %v, want %v", tc.routes, tc.unreadable, got, tc.want)
		}
	}
}

// TestTickHeadsHoldReadsThroughDoltRig: with beads on the tracker or undecided,
// the tick's one hash read goes through gastown alone. Beads holds no hash, so
// it is read every tick, and gastown, unchanged and quiet, is skipped.
func TestTickHeadsHoldReadsThroughDoltRig(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	for _, routes := range []string{trackerRoutes, undecidedRoutes} {
		town := quietWiringTown(t)
		writeRoutes(t, town, routes, false)
		memory := loadSpecAnnotated(filepath.Join(t.TempDir(), "spec_annotated.json"), "daemon-1")
		memory.noteRigRead("beads", beadsql.RigHash{Head: "b1", Working: "b2"}, now.Add(-time.Minute), 0)
		memory.noteRigRead("gastown", beadsql.RigHash{Head: "g1", Working: "g2"}, now.Add(-time.Minute), 0)
		store := &sqlChildrenClient{records: [][]string{{"gt_head", "gt_working"}, {"g1", "g2"}}}
		var opened []string
		heads := specTickHeadsHold(town, []string{"beads", "gastown"}, slingStores{pinned: func(dir string) slingStore {
			opened = append(opened, dir)
			return store
		}}, func(string, ...any) {})
		held := heads()

		if want := filepath.Join(town, "gastown", ".beads"); !reflect.DeepEqual(opened, []string{want}) || store.sql != 1 {
			t.Errorf("routes %q: opened %v with %d SQLCSV call(s), want only %s and one call", routes, opened, store.sql, want)
		}
		quiet := quietSkip(memory, held, now)
		if _, ok := held["beads"]; ok || quiet("beads") || !quiet("gastown") {
			t.Errorf("routes %q: held = %v, want no beads hash, beads read and gastown skipped", routes, held)
		}
	}
}

// TestTickHeadsHoldNoDoltRigReadsNothing: with no rig off the tracker, the tick
// holds nil and opens no store.
func TestTickHeadsHoldNoDoltRigReadsNothing(t *testing.T) {
	t.Parallel()
	town := quietWiringTown(t)
	writeRoutes(t, town, trackerRoutes+`{"prefix":"gt-","path":"gastown/mayor/rig","backend":"tracker"}`+"\n", false)
	opened := 0
	heads := specTickHeadsHold(town, []string{"beads", "gastown"}, slingStores{pinned: func(string) slingStore {
		opened++
		return &sqlChildrenClient{}
	}}, func(string, ...any) {})
	if held := heads(); held != nil || opened != 0 {
		t.Errorf("held = %v, opened %d store(s); want nil and none", held, opened)
	}
}
