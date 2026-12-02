package cmd

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	gtevents "github.com/steveyegge/gastown/internal/events"
	"github.com/steveyegge/gastown/internal/polecat"
)

// recordPoll polls the dashboard once over a one-seat town, answering the wisp
// list with none and every work read with work.
func recordPoll(t *testing.T, cache *dashSeatCache, work string) dashSeat {
	t.Helper()
	townRoot := dashSeatRigTown(t)
	cache.storeOpts = []beads.Option{beads.WithDirRunner(func(_ context.Context, _ string, args []string) ([]byte, []byte, error) {
		// The wisp list is read as a wrapper object, never the array the work
		// reads answer with (gt-c07xhh).
		if slices.Contains(args, "wisp") && slices.Contains(args, "list") {
			return []byte(`{"wisps": [], "count": 0}`), nil, nil
		}
		return []byte(work), nil, nil
	})}
	seats, err := dashSeats(townRoot, nil, true, cache, gtevents.NewDispatchReader(townRoot), fakeSessionLister{}, nil)
	if err != nil {
		t.Fatalf("dashSeats: %v", err)
	}
	if len(seats) != 1 || seats[0].Name != "nux" {
		t.Fatalf("seats = %+v, want the one nux seat", seats)
	}
	return seats[0]
}

// TestDashboardPolecatsRecordState: a seat recorded only in its intent record
// shows the state and work bead the record names.
func TestDashboardPolecatsRecordState(t *testing.T) {
	t.Parallel()
	cache := newDashSeatCache()
	cache.seatRead = func(_, _, _ string, _ *beads.AgentFields) (*beads.AgentFields, error) {
		return &beads.AgentFields{AgentState: string(beads.AgentStateDone), HookBead: "gt-work-nux"}, nil
	}
	seat := recordPoll(t, cache, `[{"id":"gt-work-nux","status":"blocked","assignee":"gastown/polecats/nux"}]`)
	if seat.Item.State != polecat.StateDone || seat.Issue == nil || seat.Issue.ID != "gt-work-nux" {
		t.Errorf("nux = state %q issue %v, want done holding gt-work-nux", seat.Item.State, seat.Issue)
	}
}

// TestDashboardPolecatsRecordCache: a record change with an unchanged agent
// bead rebuilds the row instead of serving the cached classification.
func TestDashboardPolecatsRecordCache(t *testing.T) {
	t.Parallel()
	cache := newDashSeatCache()
	cleanup := "clean"
	cache.seatRead = func(_, _, _ string, _ *beads.AgentFields) (*beads.AgentFields, error) {
		return &beads.AgentFields{CleanupStatus: cleanup}, nil
	}
	clean := recordPoll(t, cache, "[]")
	cleanup = "has_uncommitted"
	dirty := recordPoll(t, cache, "[]")
	if clean.Item.Disposition.NeedsRecovery || !dirty.Item.Disposition.NeedsRecovery {
		t.Errorf("clean recovery=%t then dirty recovery=%t, want false then true",
			clean.Item.Disposition.NeedsRecovery, dirty.Item.Disposition.NeedsRecovery)
	}
}

// TestDashboardPolecatsRecordUnreadable: an unreadable record builds a blocked
// row, and the next poll reads the record again rather than serving the error.
func TestDashboardPolecatsRecordUnreadable(t *testing.T) {
	t.Parallel()
	cache := newDashSeatCache()
	fail := true
	cache.seatRead = func(_, _, _ string, _ *beads.AgentFields) (*beads.AgentFields, error) {
		if fail {
			return nil, errors.New("reading its intent record: unreadable")
		}
		return &beads.AgentFields{}, nil
	}
	blocked := recordPoll(t, cache, "[]")
	fail = false
	next := recordPoll(t, cache, "[]")
	if blocked.Item.Disposition.Reason != "active-work" || next.Item.Disposition.Reason == "active-work" {
		t.Errorf("blocked reason %q then %q, want the read error then a fresh read",
			blocked.Item.Disposition.Reason, next.Item.Disposition.Reason)
	}
}
