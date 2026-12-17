package cmd

import (
	"errors"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

// splitTrackerDepList lists external targets id-only, as the tracker does (the
// fake leaves them out, as bd's join does); a non-nil err refuses every read.
type splitTrackerDepList struct {
	beads.Client
	external []beads.IssueDep
	err      error
}

func (s splitTrackerDepList) DepList(id, depType string) ([]beads.IssueDep, error) {
	if s.err != nil {
		return nil, s.err
	}
	local, err := s.Client.DepList(id, depType)
	return append(local, s.external...), err
}

func (s splitTrackerDepList) DepListUp(id, depType string) ([]beads.IssueDep, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.Client.DepListUp(id, depType)
}

// TestSpecSplitClientDepsTargetsKeepExternalIDOnly: an id-only external target
// comes back with the local targets.
func TestSpecSplitClientDepsTargetsKeepExternalIDOnly(t *testing.T) {
	t.Parallel()
	db := beadsfake.New()
	mustBead(t, db, beads.CreateOptions{ID: "gt-split", Title: "split"})
	mustBead(t, db, beads.CreateOptions{ID: "gt-local", Title: "local"})
	if err := db.AddTypedDependency("gt-split", "gt-local", "blocks"); err != nil {
		t.Fatalf("AddTypedDependency: %v", err)
	}
	store := splitTrackerDepList{Client: db, external: []beads.IssueDep{{ID: "external:om:gt-x", DependencyType: "blocks"}}}
	got, err := specSplitClientDeps{store}.Targets("gt-split")
	if want := []string{"gt-local", "external:om:gt-x"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("Targets() = %v, %v, want %v", got, err, want)
	}
}

// TestSpecSplitClientDepsDependentsKeepRelation: each dependent comes back with
// its relation, an external:<rig>:<id> edge included.
func TestSpecSplitClientDepsDependentsKeepRelation(t *testing.T) {
	t.Parallel()
	db := beadsfake.New()
	for _, id := range []string{"gt-split", "gt-a", "gt-b", "gt-c"} {
		mustBead(t, db, beads.CreateOptions{ID: id, Title: id})
	}
	for _, e := range [][3]string{{"gt-a", "gt-split", "blocks"}, {"gt-b", "gt-split", "related"}, {"gt-c", "external:gt:gt-split", "tracks"}} {
		if err := db.AddTypedDependency(e[0], e[1], e[2]); err != nil {
			t.Fatalf("AddTypedDependency: %v", err)
		}
	}
	got, err := specSplitClientDeps{db}.Dependents("gt-split")
	if err != nil {
		t.Fatalf("Dependents() error = %v, want none", err)
	}
	var pairs []string
	for _, d := range got {
		pairs = append(pairs, d.ID+" "+d.DependencyType)
	}
	if want := []string{"gt-a blocks", "gt-b related", "gt-c tracks"}; !slices.Equal(pairs, want) {
		t.Errorf("Dependents() = %v, want %v", pairs, want)
	}
}

// TestSpecSplitClientDepsReturnsReadErrors: a refused read is returned, not read
// as no dependents or targets.
func TestSpecSplitClientDepsReturnsReadErrors(t *testing.T) {
	t.Parallel()
	boom := errors.New("tracker refused the read")
	reader := specSplitClientDeps{splitTrackerDepList{err: boom}}
	if _, err := reader.Dependents("gt-split"); !errors.Is(err, boom) {
		t.Errorf("Dependents() error = %v, want %v", err, boom)
	}
	if _, err := reader.Targets("gt-split"); !errors.Is(err, boom) {
		t.Errorf("Targets() error = %v, want %v", err, boom)
	}
}

// specSplitTestStore is a specSplitStore built from the fake's client reads and
// a separate SQL answer. Both fields are interfaces, so the store is comparable
// and a reader built over it can be compared with ==.
type specSplitTestStore struct {
	beads.Client
	sqlStore
}

// TestSpecSplitRawDepsForByBackend: a tracker rig reads through the client, and
// a Dolt rig or a rig the route table does not name reads through SQL. Each row
// compares the reader with the one built over the store it was given.
func TestSpecSplitRawDepsForByBackend(t *testing.T) {
	t.Parallel()
	town := writeTownFiles(t, map[string]string{".beads/routes.jsonl": `{"prefix":"gt-","path":"gastown/mayor/rig","backend":"tracker"}
{"prefix":"dl-","path":"dolt/mayor/rig","backend":"dolt"}
`})
	db := beadsfake.New()
	store := specSplitTestStore{Client: db, sqlStore: db}
	tests := []struct {
		name string
		rig  string
		want specSplitRawDeps
	}{
		{"a tracker rig", "gastown", specSplitClientDeps{store}},
		{"a Dolt rig", "dolt", specSplitSQLDeps{store}},
		{"a rig the table does not name", "other", specSplitSQLDeps{store}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := specSplitRawDepsFor(town, tt.rig, store)
			if err != nil {
				t.Fatalf("specSplitRawDepsFor(%q) error = %v", tt.rig, err)
			}
			if got != tt.want {
				t.Errorf("specSplitRawDepsFor(%q) = %#v, want %#v", tt.rig, got, tt.want)
			}
		})
	}
}

// TestSpecSplitRawDepsForDecisionError: a route table naming a backend this code
// does not know, or one that cannot be read, returns an error and no reader,
// never the SQL one.
func TestSpecSplitRawDepsForDecisionError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		rig   string
		files map[string]string
	}{
		{"an unknown backend", "zebra", map[string]string{".beads/routes.jsonl": `{"prefix":"zz-","path":"zebra/mayor/rig","backend":"sqlite"}` + "\n"}},
		// routes.jsonl as a directory is a table that cannot be read.
		{"an unreadable route table", "gastown", map[string]string{".beads/routes.jsonl/keep": ""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := writeTownFiles(t, tt.files)
			got, err := specSplitRawDepsFor(town, tt.rig, beadsfake.New())
			if err == nil || got != nil {
				t.Errorf("specSplitRawDepsFor(%q) = %T, %v; want no reader and an error", tt.rig, got, err)
			}
		})
	}
}
