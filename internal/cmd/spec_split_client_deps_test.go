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
