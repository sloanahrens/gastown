package daemon

import (
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/land"
)

const unparkHolder = "gastown/polecats/capable"

// failingReleaseClient answers Show from the store and refuses every release
// with err, so a test can drive the write-failure path of unparkDeferredBead.
type failingReleaseClient struct {
	beads.Client
	err error
}

func (c failingReleaseClient) ReleaseIfAssignee(string, string) (bool, error) {
	return false, c.err
}

func TestUnparkDeferredBead(t *testing.T) {
	t.Parallel()
	showErr := errors.New("show failed")
	writeErr := errors.New("release failed")
	tests := []struct {
		name, status, assignee, holder string
		showErr, writeErr              error
		want                           bool
	}{
		{"holder", "deferred", unparkHolder, unparkHolder, nil, nil, true},
		{"another actor", "deferred", "gastown/polecats/other", unparkHolder, nil, nil, false},
		{"no assignee", "deferred", "", unparkHolder, nil, nil, false},
		{"empty holder", "deferred", "", "", nil, nil, false},
		{"open", "open", unparkHolder, unparkHolder, nil, nil, false},
		{"closed", "closed", unparkHolder, unparkHolder, nil, nil, false},
		{"absent", "", "", unparkHolder, nil, nil, false},
		{"show fails", "deferred", unparkHolder, unparkHolder, showErr, nil, false},
		{"release fails", "deferred", unparkHolder, unparkHolder, nil, writeErr, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store := beadsfake.New()
			if tt.status != "" {
				store.Seed(beads.Issue{ID: "gt-work1", Status: tt.status, Assignee: tt.assignee})
			}
			store.FailWith("show", tt.showErr)
			var client beads.Client = store
			if tt.writeErr != nil {
				client = failingReleaseClient{Client: store, err: tt.writeErr}
			}
			got, err := unparkDeferredBead(client, "gt-work1", tt.holder)
			wantErr := tt.showErr
			if tt.writeErr != nil {
				wantErr = tt.writeErr
			}
			if got != tt.want || !errors.Is(err, wantErr) {
				t.Fatalf("unparkDeferredBead = %v, %v; want %v, %v", got, err, tt.want, wantErr)
			}
			page, err := store.EventsTail(0, 0)
			if err != nil {
				t.Fatal(err)
			}
			if wrote := len(page.Records) > 0; wrote != tt.want {
				t.Errorf("%d journal records; want a write only for a release", len(page.Records))
			}
			if tt.status == "" || tt.showErr != nil {
				return
			}
			is, err := store.Show("gt-work1")
			if err != nil {
				t.Fatal(err)
			}
			wantStatus, wantAssignee := tt.status, tt.assignee
			if tt.want {
				wantStatus, wantAssignee = "open", ""
			}
			if is.Status != wantStatus || is.Assignee != wantAssignee {
				t.Errorf("bead %s held by %q; want %s, %q", is.Status, is.Assignee, wantStatus, wantAssignee)
			}
		})
	}
}

func TestUnparkDeferredBeadKeepsALandedBead(t *testing.T) {
	t.Parallel()
	store := beadsfake.New()
	store.Seed(beads.Issue{ID: "gt-work1", Status: "deferred", Assignee: unparkHolder,
		Notes: land.LandingNoteMarker + "\nlanded_commit: 0123abc\n"})
	got, err := unparkDeferredBead(store, "gt-work1", unparkHolder)
	if got || err != nil {
		t.Fatalf("unparkDeferredBead = %v, %v; want false, nil", got, err)
	}
	is, err := store.Show("gt-work1")
	if err != nil {
		t.Fatal(err)
	}
	if is.Status != "deferred" || is.Assignee != unparkHolder {
		t.Errorf("bead %s held by %q; want deferred, %q", is.Status, is.Assignee, unparkHolder)
	}
	page, err := store.EventsTail(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(page.Records); n != 0 {
		t.Errorf("%d journal records; want none", n)
	}
}
