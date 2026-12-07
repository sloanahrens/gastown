package beads

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// newThreeStoreTown builds a store at the town root and in each of two rigs.
// It returns the town, the contexts keyed by resolved beads dir, and the middle
// search dir: RigNames sorts, so alpha sits between the town and beta.
func newThreeStoreTown(t *testing.T) (town string, contexts map[string][]*Issue, middle string) {
	t.Helper()
	town = t.TempDir()
	contexts = make(map[string][]*Issue)
	for _, label := range []string{"town", "alpha", "beta"} {
		dir := town
		if label != "town" {
			dir = filepath.Join(town, label)
		}
		if err := os.MkdirAll(filepath.Join(dir, ".beads"), 0o755); err != nil {
			t.Fatal(err)
		}
		contexts[ResolveBeadsDir(dir)] = []*Issue{{ID: label + "-ctx", Description: "sling context for " + label}}
	}
	writeTownRegistry(t, town, "alpha", "beta")
	return town, contexts, filepath.Join(town, "alpha")
}

// A store that fails in the middle of the town must not hide the records of
// the stores that answered, and its error must name the failed store.
func TestListOpenSlingContextRecordsPartialReturnsWhatAnswered(t *testing.T) {
	t.Parallel()
	town, contexts, middle := newThreeStoreTown(t)
	broken := errors.New("bd list failed")
	open := func(dir string) Client {
		if dir == middle {
			return &slingScanStore{err: broken}
		}
		return &slingScanStore{issues: contexts[ResolveBeadsDir(dir)]}
	}

	records, errs := listOpenSlingContextRecordsPartial(town, open)

	var ids []string
	for _, rec := range records {
		ids = append(ids, rec.Issue.ID)
	}
	if want := []string{"town-ctx", "beta-ctx"}; !reflect.DeepEqual(ids, want) {
		t.Errorf("records = %v, want the answering stores' records %v", ids, want)
	}
	if len(errs) != 1 {
		t.Fatalf("errors = %v, want one error for the one failed store", errs)
	}
	if !errors.Is(errs[0], broken) {
		t.Errorf("error = %v, want the failed store's error", errs[0])
	}
	if failed := ResolveBeadsDir(middle); !strings.Contains(errs[0].Error(), failed) {
		t.Errorf("error = %q, want it to name %s", errs[0], failed)
	}
}

// The fail-closed read must not read a partial scan as "only these are
// scheduled": one failed store means an error and no records.
func TestListOpenSlingContextRecordsFailsClosedOnAPartialStore(t *testing.T) {
	t.Parallel()
	town, contexts, middle := newThreeStoreTown(t)
	open := func(dir string) Client {
		if dir == middle {
			return &slingScanStore{err: errors.New("bd list failed")}
		}
		return &slingScanStore{issues: contexts[ResolveBeadsDir(dir)]}
	}

	records, err := listOpenSlingContextRecords(town, open)
	if err == nil {
		t.Fatalf("list with a failed store = %v, want an error", records)
	}
	if records != nil {
		t.Errorf("list returned %d records beside its error; a partial list must read as no list", len(records))
	}
}

// A town or registry that cannot be loaded is one error and no records, not
// one error per store.
func TestListOpenSlingContextRecordsPartialUnloadableTownIsOneError(t *testing.T) {
	t.Parallel()
	records, errs := ListOpenSlingContextRecordsPartial(filepath.Join(t.TempDir(), "missing"))
	if records != nil {
		t.Errorf("records = %v, want none", records)
	}
	if len(errs) != 1 {
		t.Errorf("errors = %v, want exactly one", errs)
	}
}
