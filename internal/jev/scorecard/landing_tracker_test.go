package scorecard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

var errTrackerRead = errors.New("tracker read failed")

// trackerStore is the tracker store, with Comments answered by comments.
type trackerStore struct {
	beads.TrackerStore
	comments func(id string) ([]beads.Comment, error)
}

func (s trackerStore) Comments(id string) ([]beads.Comment, error) { return s.comments(id) }

// trackerTown is a town whose gastown rig is on the tracker, read from store.
// bdCalls counts the bd calls a read makes.
func trackerTown(t *testing.T, store trackerStore) (tn *townNotes, bdCalls *int) {
	t.Helper()
	town := t.TempDir()
	route := `{"prefix":"gt-","path":"gastown/mayor/rig","backend":"tracker"}` + "\n"
	for path, data := range map[string]string{
		filepath.Join(town, "mayor", "town.json"):           "{}\n",
		filepath.Join(town, ".beads", beads.RoutesFileName): route,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bdCalls = new(int)
	run := func(context.Context, []string) ([]byte, []byte, error) {
		*bdCalls++
		return nil, nil, errors.New("bd ran on a tracker rig")
	}
	open := func(string, string) (beads.TrackerStore, error) { return store, nil }
	rig := filepath.Join(town, "gastown", "mayor", "rig", ".beads")
	tn = &townNotes{town: town, stores: map[string]*beads.Beads{
		"gastown": beads.New(rig, beads.WithTrackerOpener(open), beads.WithRunner(run)),
	}}
	return tn, bdCalls
}

// TestTownNotesTrackerCommentsReadsEachBead: each id is read through the store
// with no bd call. A bead the store holds keeps its comments, empty when it has
// none; an id the store does not hold is left out.
func TestTownNotesTrackerCommentsReadsEachBead(t *testing.T) {
	t.Parallel()
	held := map[string][]beads.Comment{
		"gt-a": {{IssueID: "gt-a", Author: "daemon", Text: "stood down"}},
		"gt-b": nil,
	}
	tn, bdCalls := trackerTown(t, trackerStore{comments: func(id string) ([]beads.Comment, error) {
		c, ok := held[id]
		if !ok {
			return nil, beads.ErrNotFound
		}
		return c, nil
	}})

	got, err := tn.Comments("gastown", []string{"gt-a", "gt-b", "gt-missing"})
	if err != nil {
		t.Fatalf("Comments: %v", err)
	}
	if *bdCalls != 0 {
		t.Fatalf("bd ran %d time(s) on a tracker rig, want none", *bdCalls)
	}
	if !slices.Equal(got["gt-a"], held["gt-a"]) {
		t.Errorf("gt-a's comments = %+v, want %+v", got["gt-a"], held["gt-a"])
	}
	if _, ok := got["gt-b"]; !ok {
		t.Errorf("gt-b has no entry, want an empty one: the store holds it")
	}
	if _, ok := got["gt-missing"]; ok {
		t.Errorf("gt-missing has an entry, want absent: the store does not hold it")
	}
}

// TestTownNotesTrackerCommentsReturnsOtherErrors: a read that fails for any
// reason but a missing bead fails the batch with that error.
func TestTownNotesTrackerCommentsReturnsOtherErrors(t *testing.T) {
	t.Parallel()
	tn, _ := trackerTown(t, trackerStore{comments: func(id string) ([]beads.Comment, error) {
		if id == "gt-c" {
			return nil, errTrackerRead
		}
		return nil, nil
	}})

	got, err := tn.Comments("gastown", []string{"gt-a", "gt-c"})
	if !errors.Is(err, errTrackerRead) {
		t.Fatalf("Comments error = %v, want %v", err, errTrackerRead)
	}
	if got != nil {
		t.Errorf("Comments = %+v, want nil with the error", got)
	}
}

// TestTownNotesTrackerCommentsRefusesUnreadableRoutes: an unreadable route table
// is an error, and the rig is not read as off the tracker.
func TestTownNotesTrackerCommentsRefusesUnreadableRoutes(t *testing.T) {
	t.Parallel()
	tn, bdCalls := trackerTown(t, trackerStore{comments: func(string) ([]beads.Comment, error) {
		return nil, nil
	}})
	routes := filepath.Join(tn.town, ".beads", beads.RoutesFileName)
	if err := os.Remove(routes); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(routes, 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := tn.Comments("gastown", []string{"gt-a"}); err == nil {
		t.Fatal("Comments error = nil, want the unreadable route table")
	}
	if *bdCalls != 0 {
		t.Fatalf("bd ran %d time(s) after an unreadable route table, want none", *bdCalls)
	}
}
