package daemon

import (
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

const unparkHolder = "gastown/polecats/capable"

func TestUnparkDeferredBead(t *testing.T) {
	t.Parallel()
	showErr := errors.New("show failed")
	tests := []struct {
		name, status, assignee string
		fail                   error
		want                   bool
	}{
		{"holder", "deferred", unparkHolder, nil, true},
		{"another actor", "deferred", "gastown/polecats/other", nil, false},
		{"no assignee", "deferred", "", nil, false},
		{"open", "open", unparkHolder, nil, false},
		{"closed", "closed", unparkHolder, nil, false},
		{"show fails", "deferred", unparkHolder, showErr, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store := beadsfake.New()
			store.Seed(beads.Issue{ID: "gt-work1", Status: tt.status, Assignee: tt.assignee})
			store.FailWith("show", tt.fail)
			got, err := unparkDeferredBead(store, "gt-work1", unparkHolder)
			if !errors.Is(err, tt.fail) || got != tt.want {
				t.Fatalf("unparkDeferredBead = %v, %v; want %v, %v", got, err, tt.want, tt.fail)
			}
			if tt.fail != nil {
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
			page, err := store.EventsTail(0, 0)
			if err != nil {
				t.Fatal(err)
			}
			if is.Status != wantStatus || is.Assignee != wantAssignee || (len(page.Records) > 0) != tt.want {
				t.Errorf("bead %s held by %q, %d journal records; want %s, %q and a write only for a release", is.Status, is.Assignee, len(page.Records), wantStatus, wantAssignee)
			}
		})
	}
}
