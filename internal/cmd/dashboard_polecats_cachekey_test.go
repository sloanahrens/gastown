package cmd

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	gtevents "github.com/steveyegge/gastown/internal/events"
)

// cacheKeySeat polls one gastown/nux seat over a mutable agent-bead
// description whose write time never moves, counting the merge-request reads
// so a cache hit is visible.
func cacheKeySeat(t *testing.T) (*string, *int, func() polecatInventoryItem) {
	t.Helper()
	townRoot := dashSeatRigTown(t)
	desc, mrReads := "", 0
	run := func(_ context.Context, _ string, args []string) ([]byte, []byte, error) {
		switch {
		case slices.Contains(args, "wisp") && slices.Contains(args, "list"):
			return []byte(`{"wisps": [], "count": 0}`), nil, nil
		case slices.Contains(args, "--label=gt:merge-request"):
			mrReads++
		case slices.Contains(args, "--label=gt:agent"):
			id := beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(townRoot, "gastown"), "gastown", "nux")
			return []byte(fmt.Sprintf(`[{"id":%q,"description":%q,"updated_at":"2020-01-01T00:00:00Z"}]`, id, desc)), nil, nil
		}
		return []byte("[]"), nil, nil
	}
	cache := newDashSeatCache()
	cache.now = func() time.Time { return time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC) }
	cache.storeOpts = []beads.Option{beads.WithDirRunner(run)}
	return &desc, &mrReads, func() polecatInventoryItem {
		seats, err := dashSeats(townRoot, nil, true, cache, gtevents.NewDispatchReader(townRoot), fakeSessionLister{}, nil)
		if err != nil || len(seats) != 1 {
			t.Fatalf("dashSeats = %+v, %v; want the one seat", seats, err)
		}
		return seats[0].Item
	}
}

// TestDashboardPolecatsCacheKeyChanges: one agent field changing, with the
// bead's write time the same, rebuilds the row.
func TestDashboardPolecatsCacheKeyChanges(t *testing.T) {
	t.Parallel()
	tests := []struct{ before, after, want string }{
		{"agent_state: idle", "agent_state: done", "done"},
		{"hook_bead: gt-gone", "hook_bead: gt-other", "gt-other"},
		{"cleanup_status: clean", "cleanup_status: has_uncommitted", "has_uncommitted"},
		{"branch: first", "branch: second", "second"},
	}
	for _, tc := range tests {
		t.Run(tc.want, func(t *testing.T) {
			t.Parallel()
			desc, _, poll := cacheKeySeat(t)
			*desc = tc.before
			before := fmt.Sprintf("%+v", poll())
			*desc = tc.after
			if after := fmt.Sprintf("%+v", poll()); after == before || !strings.Contains(after, tc.want) {
				t.Fatalf("%q changed with the same bead time: row %q then %q, want %q", tc.before, before, after, tc.want)
			}
		})
	}
}

// TestDashboardPolecatsCacheKeyCoversWriterlessFields: a writerless agent
// field still changes the key, so a change to it rebuilds the row instead of
// serving a cached one. The row stops reading these fields in the next task;
// the key must still move then, so a change rebuilds an equal row rather than
// leaving a stale one cached.
func TestDashboardPolecatsCacheKeyCoversWriterlessFields(t *testing.T) {
	t.Parallel()
	updated := time.Date(2026, 10, 3, 18, 0, 0, 0, time.UTC)
	now, grace := updated.Add(time.Minute), 2*time.Minute
	const id = "gt-gastown-polecat-nux"
	clear := &beads.AgentFields{}
	tests := []struct {
		name  string
		field *beads.AgentFields
	}{
		{"active_mr", &beads.AgentFields{ActiveMR: "gt-mr-new"}},
		{"mr_failed", &beads.AgentFields{MRFailed: true}},
		{"push_failed", &beads.AgentFields{PushFailed: true}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			set := dashSeatKey(updated, now, grace, id, false, tc.field)
			unset := dashSeatKey(updated, now, grace, id, false, clear)
			if set == unset {
				t.Fatalf("%s set and clear share the key %q", tc.name, set)
			}
		})
	}
}

// TestDashboardPolecatsCacheKeySame: an unchanged record reuses the cached
// row, so the second poll reads no merge request.
func TestDashboardPolecatsCacheKeySame(t *testing.T) {
	t.Parallel()
	desc, mrReads, poll := cacheKeySeat(t)
	*desc = "hook_bead: gt-gone"
	poll()
	poll()
	if *mrReads != 1 {
		t.Fatalf("two polls of one unchanged seat read merge requests %d times, want 1", *mrReads)
	}
}

// TestDashboardPolecatsCacheKeyCannotBeForged: an active-work id holding the
// key's ":" and "|" separators must not read as another part's value.
func TestDashboardPolecatsCacheKeyCannotBeForged(t *testing.T) {
	t.Parallel()
	updated := time.Date(2026, 10, 3, 18, 0, 0, 0, time.UTC)
	now, grace := updated.Add(time.Minute), 2*time.Minute
	fields := &beads.AgentFields{AgentState: "idle"}
	const id = `gt-a:true|false`
	forged := dashSeatKey(updated, now, grace, id, false, fields)
	// The quote keeps the id's separators inside one part, so an unquoted
	// splice is what would let another pair read them as its own.
	if !strings.Contains(forged, fmt.Sprintf("%q", id)) {
		t.Errorf("the key %q does not quote the id %q", forged, id)
	}
	if dashSeatKey(updated, now, grace, "gt-a", true, fields) == forged || dashSeatKey(updated, now, grace, "gt-a", false, fields) == forged {
		t.Errorf("id %q shares its key %q with another pair", id, forged)
	}
}
