package scorecard

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

// batchBeads serves beads from a map and counts the calls made to it, one at a
// time and in batches. A missing id is beads.ErrNotFound for Show and absent
// from a batch, as the production reader does it.
type batchBeads struct {
	issues  map[string]*beads.Issue
	shows   []string
	batches [][]string
	// batchErr fails every batch, leaving a one-at-a-time read to answer.
	batchErr error
}

func (b *batchBeads) Show(id string) (*beads.Issue, error) {
	b.shows = append(b.shows, id)
	if issue, ok := b.issues[id]; ok {
		return issue, nil
	}
	return nil, beads.ErrNotFound
}

func (b *batchBeads) ShowMultiple(ids []string) (map[string]*beads.Issue, error) {
	b.batches = append(b.batches, append([]string(nil), ids...))
	if b.batchErr != nil {
		return nil, b.batchErr
	}
	out := map[string]*beads.Issue{}
	for _, id := range ids {
		if issue, ok := b.issues[id]; ok {
			out[id] = issue
		}
	}
	return out, nil
}

func TestShowAllBatchesDedupesAndFallsBack(t *testing.T) {
	t.Parallel()
	issues := map[string]*beads.Issue{}
	var ids []string
	for i := range 250 {
		id := fmt.Sprintf("gt-%03d", i)
		issues[id] = &beads.Issue{ID: id}
		ids = append(ids, id, id)
	}
	ids = append(ids, "", "--flag", "gt-missing")
	store := &batchBeads{issues: issues}

	got, err := showAll(store, ids)
	if err != nil {
		t.Errorf("showAll: %v", err)
	}
	if len(got) != 250 {
		t.Errorf("showAll found %d beads, want 250", len(got))
	}
	if len(store.batches) != 3 {
		t.Errorf("showAll made %d batch calls for 251 distinct ids, want 3", len(store.batches))
	}
	for _, batch := range store.batches {
		for _, id := range batch {
			if id == "" || strings.HasPrefix(id, "-") {
				t.Errorf("showAll sent %q to bd", id)
			}
		}
	}
	if len(store.shows) != 0 {
		t.Errorf("showAll read %d beads one at a time", len(store.shows))
	}

	if got, err := showAll(struct{}{}, ids); got != nil || err != nil {
		t.Errorf("a reader that cannot batch gave %d beads and error %v, want none", len(got), err)
	}
	failing := &batchBeads{issues: issues, batchErr: errors.New("bd down")}
	if got, err := showAll(failing, ids); len(got) != 0 || err == nil || !strings.Contains(err.Error(), "bd down") {
		t.Errorf("a failed batch gave %d beads and error %v, want none and the batch error", len(got), err)
	}
}

// listingBeads is a store that also answers one list query for many ids.
type listingBeads struct {
	*batchBeads
	lists [][]string
}

func (l *listingBeads) ListByIDs(ids []string) (map[string]*beads.Issue, error) {
	l.lists = append(l.lists, append([]string(nil), ids...))
	out := map[string]*beads.Issue{}
	for _, id := range ids {
		if issue, ok := l.issues[id]; ok {
			out[id] = issue
		}
	}
	return out, nil
}

// A store that can list reads its own beads in one query per chunk, and a show
// batch is left for the ids the query did not return.
func TestShowAllListsFirstAndBatchesTheRest(t *testing.T) {
	t.Parallel()
	issues := map[string]*beads.Issue{}
	var ids []string
	for i := range 250 {
		id := fmt.Sprintf("gt-%03d", i)
		issues[id] = &beads.Issue{ID: id}
		ids = append(ids, id)
	}
	// hq-wisp-1 is held by the store but not listed (a wisp); gt-missing is nowhere.
	store := &listingBeads{batchBeads: &batchBeads{issues: issues}}
	listed := store.batchBeads.issues
	delete(listed, "hq-wisp-1")
	wisp := &beads.Issue{ID: "hq-wisp-1"}
	ids = append(ids, "hq-wisp-1", "gt-missing")
	showOnly := &wispOnlyBatch{listingBeads: store, wisp: wisp}

	got, err := showAll(showOnly, ids)
	if err != nil {
		t.Errorf("showAll: %v", err)
	}
	if len(got) != 251 || got["hq-wisp-1"] == nil {
		t.Errorf("showAll found %d beads, want the 250 listed and the wisp", len(got))
	}
	if len(store.lists) != 3 {
		t.Errorf("list queries = %d for 252 ids, want 3", len(store.lists))
	}
	if len(showOnly.batches) != 1 || len(showOnly.batches[0]) != 2 {
		t.Errorf("show batches = %v, want one batch of the 2 ids the lists missed", showOnly.batches)
	}
	// The one show is the check of the lists against a show.
	if len(store.shows) != 1 {
		t.Errorf("beads read one at a time: %v, want the one check read", store.shows)
	}
}

// wispOnlyBatch adds a wisp to what ShowMultiple can return.
type wispOnlyBatch struct {
	*listingBeads
	wisp    *beads.Issue
	batches [][]string
}

func (w *wispOnlyBatch) ShowMultiple(ids []string) (map[string]*beads.Issue, error) {
	w.batches = append(w.batches, append([]string(nil), ids...))
	out := map[string]*beads.Issue{}
	for _, id := range ids {
		if id == w.wisp.ID {
			out[id] = w.wisp
		}
	}
	return out, nil
}

// A reader that is a beads.Client (what the adapters open in production) is
// listed through beads.ListByIDs, with one query for every id it holds and the
// rest left to the show batch.
func TestShowAllListsAClientThroughListByIDs(t *testing.T) {
	t.Parallel()
	fake := beadsfake.New()
	a, err := fake.Create(beads.CreateOptions{Title: "a", Priority: -1})
	if err != nil {
		t.Fatal(err)
	}
	b, err := fake.Create(beads.CreateOptions{Title: "b", Priority: -1})
	if err != nil {
		t.Fatal(err)
	}
	if err := fake.CloseWithReason("done", b.ID); err != nil {
		t.Fatal(err)
	}

	got, err := showAll(fake, []string{a.ID, b.ID, "gt-missing"})
	if err != nil {
		t.Errorf("showAll: %v", err)
	}
	if len(got) != 2 || got[a.ID] == nil || got[b.ID] == nil || got[b.ID].Status != "closed" {
		t.Errorf("showAll over a Client = %v, want both held beads, whatever their status", got)
	}
}

// An unset priority reads "0" and is not a set field, so it adds nothing to the
// count that picks the bead bd list is checked against.
func TestLabelFieldsSetLeavesUnsetPriorityOut(t *testing.T) {
	t.Parallel()
	if got := labelFieldsSet(&beads.Issue{Status: "open"}); got != 1 {
		t.Errorf("labelFieldsSet(status only) = %d, want 1", got)
	}
	if got := labelFieldsSet(&beads.Issue{Status: "open", Priority: 2}); got != 2 {
		t.Errorf("labelFieldsSet(status and priority) = %d, want 2", got)
	}
	if got := labelFieldsSet(&beads.Issue{}); got != 0 {
		t.Errorf("labelFieldsSet(empty) = %d, want 0", got)
	}
}
