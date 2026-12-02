package cmd

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
)

var recordTimes = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

// recordTown is a town root: the records the test writes live under it.
func recordTown(t *testing.T) string {
	t.Helper()
	town := t.TempDir()
	if err := os.MkdirAll(filepath.Join(town, "mayor"), 0o755); err != nil {
		t.Fatalf("creating the town marker directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(town, "mayor", "town.json"), []byte("{}"), 0o644); err != nil {
		t.Fatalf("writing the town marker: %v", err)
	}
	return town
}

// writeRecord writes a seat's intent record through the production writer.
func writeRecord(t *testing.T, town, rig, role, name string, updated time.Time) {
	t.Helper()
	_, err := intent.Update(town, intent.Seat{Rig: rig, Role: role, Name: name}, func(r *intent.Record) error {
		r.UpdatedAt = updated
		return nil
	})
	if err != nil {
		t.Fatalf("writing the intent record for %s/%s/%s: %v", rig, role, name, err)
	}
}

// placeFile writes data at path, creating its parents.
func placeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("creating %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
}

// newestFromRecords drives the production resolver under test.
func newestFromRecords(t *testing.T, town, rig string) (intent.Seat, bool, error) {
	t.Helper()
	return newestPolecatRecord(town, rig)
}

// Of two records in different rigs the newest wins, and a town-level record
// directly under agents/ is not a rig.
func TestAgentsResolveRecordNewest(t *testing.T) {
	t.Parallel()
	town := recordTown(t)
	placeFile(t, filepath.Join(town, ".runtime", "agents", "deacon.json"), "{}")
	writeRecord(t, town, "gastown", constants.RolePolecat, "older", recordTimes)
	writeRecord(t, town, "beads", constants.RolePolecat, "newer", recordTimes.Add(time.Hour))

	seat, found, err := newestFromRecords(t, town, "")
	if want := (intent.Seat{Rig: "beads", Role: constants.RolePolecat, Name: "newer"}); err != nil || !found || seat != want {
		t.Fatalf("newest = %v, found %v, error %v; want %v", seat, found, err, want)
	}
}

// A directory that cannot be listed, or a record that cannot be read, is an error.
func TestAgentsResolveRecordError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		town func(t *testing.T) string
		rig  string
	}{
		{
			name: "agents directory unreadable",
			town: func(t *testing.T) string {
				town := recordTown(t)
				placeFile(t, filepath.Join(town, ".runtime", "agents"), "")
				return town
			},
		},
		{
			name: "rig directory unreadable",
			town: func(t *testing.T) string {
				town := recordTown(t)
				placeFile(t, filepath.Join(town, ".runtime", "agents", "gastown"), "")
				return town
			},
			rig: "gastown",
		},
		{
			name: "rig directory unreadable, every rig",
			town: func(t *testing.T) string {
				town := recordTown(t)
				placeFile(t, filepath.Join(town, ".runtime", "agents", "gastown"), "")
				return town
			},
		},
		{
			name: "malformed record",
			town: func(t *testing.T) string {
				town := recordTown(t)
				placeFile(t, filepath.Join(town, ".runtime", "agents", "gastown", "polecat.flint.json"), "{not json")
				return town
			},
			rig: "gastown",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			seat, found, err := newestFromRecords(t, tt.town(t), tt.rig)
			if err == nil {
				t.Fatalf("newest = %v, found %v, no error; want an error", seat, found)
			}
			if found || seat != (intent.Seat{}) {
				t.Fatalf("newest = %v, found %v alongside the error %v; want no seat", seat, found, err)
			}
		})
	}
}

// A record removed after intent.Exists saw it reads as an empty record; it is
// never a seat, and a real record beside it still answers.
func TestAgentsResolveRecordRemoved(t *testing.T) {
	t.Parallel()
	town := recordTown(t)
	placeFile(t, filepath.Join(town, ".runtime", "agents", "gastown", "polecat.ghost.json"), "{}")
	seat, found, err := newestFromRecords(t, town, "")
	if err != nil || found || seat != (intent.Seat{}) {
		t.Fatalf("newest = %v, found %v, error %v; want no seat for an empty record", seat, found, err)
	}
	writeRecord(t, town, "beads", constants.RolePolecat, "real", recordTimes)
	seat, found, err = newestFromRecords(t, town, "")
	if want := (intent.Seat{Rig: "beads", Role: constants.RolePolecat, Name: "real"}); err != nil || !found || seat != want {
		t.Fatalf("newest = %v, found %v, error %v; want %v", seat, found, err, want)
	}
}

// A named rig sees only its own records, and equal times go to the smaller
// seat string.
func TestAgentsResolveRecordScope(t *testing.T) {
	t.Parallel()
	t.Run("named rig", func(t *testing.T) {
		t.Parallel()
		town := recordTown(t)
		writeRecord(t, town, "gastown", constants.RolePolecat, "newest", recordTimes.Add(time.Hour))
		writeRecord(t, town, "beads", constants.RolePolecat, "older", recordTimes)
		seat, found, err := newestFromRecords(t, town, "beads")
		if want := (intent.Seat{Rig: "beads", Role: constants.RolePolecat, Name: "older"}); err != nil || !found || seat != want {
			t.Fatalf("newest in beads = %v, found %v, error %v; want %v", seat, found, err, want)
		}
	})
	t.Run("tie goes to the smaller seat", func(t *testing.T) {
		t.Parallel()
		town := recordTown(t)
		// The listing order (alpha, then alpha.beta) is not the seat-string
		// order (alpha.beta/... sorts first), so only the tie-break picks it.
		writeRecord(t, town, "alpha", constants.RolePolecat, "one", recordTimes)
		writeRecord(t, town, "alpha.beta", constants.RolePolecat, "two", recordTimes)
		seat, found, err := newestFromRecords(t, town, "")
		if want := (intent.Seat{Rig: "alpha.beta", Role: constants.RolePolecat, Name: "two"}); err != nil || !found || seat != want {
			t.Fatalf("newest = %v, found %v, error %v; want %v", seat, found, err, want)
		}
	})
}

// A town with no record answers not found and no error, whether every rig is
// searched or one is named.
func TestAgentsResolveRecordNone(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		rig  string
	}{
		{name: "every rig"},
		{name: "a named rig", rig: "gastown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			seat, found, err := newestFromRecords(t, recordTown(t), tt.rig)
			if err != nil {
				t.Fatalf("finding a record in an empty town: %v", err)
			}
			if found || seat != (intent.Seat{}) {
				t.Fatalf("newest = %v, found %v; want not found", seat, found)
			}
		})
	}
}
