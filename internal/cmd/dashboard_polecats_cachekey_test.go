package cmd

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	gtevents "github.com/steveyegge/gastown/internal/events"
	"github.com/steveyegge/gastown/internal/polecat"
)

// dashSeatRigTown lays out a town with one rig and one polecat, so a poll
// reaches the seat's merge-request read.
func dashSeatRigTown(t *testing.T) string {
	t.Helper()
	rigPath := routeRigTown(t, beads.BackendTracker)
	seatBuildWorktree(t, rigPath)
	townRoot := filepath.Dir(rigPath)
	writeTestFile(t, filepath.Join(townRoot, "mayor", "rigs.json"), `{"version":1,"rigs":{"gastown":{}}}`)
	return townRoot
}

// mentionsMergeRequest reports whether a bd call names the merge-request label
// in any spelling: --label=gt:merge-request, --label gt:merge-request, or the
// label inside a query's text. A count on one spelling would miss the others.
func mentionsMergeRequest(args []string) bool {
	return slices.ContainsFunc(args, func(arg string) bool { return strings.Contains(arg, "merge-request") })
}

// cacheKeySeat polls one gastown/nux seat over a mutable seat read whose record
// time never moves, counting the merge-request reads the runner sees. The agent
// bead no longer supplies a seat field, so the injected read parses the
// fixture's fields instead.
func cacheKeySeat(t *testing.T) (*string, *int, func() polecatInventoryItem) {
	t.Helper()
	desc, mrReads, _, poll := cacheKeySeatWithCache(t)
	return desc, mrReads, poll
}

// cacheKeySeatWithCache is cacheKeySeat plus the seat cache it polls through, so
// a test can plant a row under the seat's key and watch the next poll reuse it.
func cacheKeySeatWithCache(t *testing.T) (*string, *int, *dashSeatCache, func() polecatInventoryItem) {
	t.Helper()
	townRoot := dashSeatRigTown(t)
	desc, mrReads := "", 0
	run := func(_ context.Context, _ string, args []string) ([]byte, []byte, error) {
		switch {
		case slices.Contains(args, "wisp") && slices.Contains(args, "list"):
			return []byte(`{"wisps": [], "count": 0}`), nil, nil
		case mentionsMergeRequest(args):
			mrReads++
		case slices.Contains(args, "--label=gt:agent"):
			id := beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(townRoot, "gastown"), "gastown", "nux")
			return []byte(fmt.Sprintf(`[{"id":%q,"updated_at":"2020-01-01T00:00:00Z"}]`, id)), nil, nil
		}
		return []byte("[]"), nil, nil
	}
	cache := newDashSeatCache()
	cache.now = func() time.Time { return time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC) }
	cache.storeOpts = []beads.Option{beads.WithDirRunner(run)}
	cache.seatRead = func(_, _, _ string, _ *beads.AgentFields) (*beads.AgentFields, error) {
		return beads.ParseAgentFields(desc), nil
	}
	poll := func() polecatInventoryItem {
		seats, err := dashSeats(townRoot, nil, true, cache, gtevents.NewDispatchReader(townRoot), fakeSessionLister{}, nil)
		if err != nil || len(seats) != 1 {
			t.Fatalf("dashSeats = %+v, %v; want the one seat", seats, err)
		}
		return seats[0].Item
	}
	return &desc, &mrReads, cache, poll
}

// TestDashboardPolecatsCacheKeyChanges: one seat field changing, with the
// record's time the same, rebuilds the row.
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
				t.Fatalf("%q changed with the same record time: row %q then %q, want %q", tc.before, before, after, tc.want)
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

// TestDashboardPolecatsCacheKeySame: an unchanged record reuses the cached row.
// A re-classified seat reads no merge request now, so reuse is shown by planting
// a sentinel row under the seat's key and seeing the next poll serve it back.
func TestDashboardPolecatsCacheKeySame(t *testing.T) {
	t.Parallel()
	desc, _, cache, poll := cacheKeySeatWithCache(t)
	*desc = "hook_bead: gt-gone"
	poll()
	cached, ok := cache.m["gastown/nux"]
	if !ok {
		t.Fatal("the first poll cached no row for gastown/nux")
	}
	const sentinel = "gt-sentinel"
	cache.put("gastown/nux", cached.key, polecatInventoryItem{Issue: sentinel})
	if got := poll(); got.Issue != sentinel {
		t.Fatalf("a second poll of the unchanged record rebuilt the row (Issue %q), want the cached sentinel %q", got.Issue, sentinel)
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

// beadRetirePoll polls the one gastown/nux seat whose agent bead carries desc,
// with the seat read the caller supplies. The bd runner answers the hook bead's
// work whenever it is asked for, so a row built from the bead would show it.
func beadRetirePoll(t *testing.T, seatRead seatFieldsReader, desc string) dashSeat {
	t.Helper()
	townRoot := dashSeatRigTown(t)
	agentID := beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(townRoot, "gastown"), "gastown", "nux")
	run := func(_ context.Context, _ string, args []string) ([]byte, []byte, error) {
		switch {
		case slices.Contains(args, "wisp") && slices.Contains(args, "list"):
			return []byte(`{"wisps": [], "count": 0}`), nil, nil
		case slices.Contains(args, "--label=gt:agent"):
			return []byte(fmt.Sprintf(`[{"id":%q,"description":%q,"updated_at":"2020-01-01T00:00:00Z"}]`, agentID, desc)), nil, nil
		case slices.Contains(args, "gt-bead-work"):
			return []byte(fmt.Sprintf(`[{"id":"gt-bead-work","status":"blocked","assignee":%q}]`, "gastown/polecats/nux")), nil, nil
		}
		return []byte("[]"), nil, nil
	}
	cache := newDashSeatCache()
	cache.storeOpts = []beads.Option{beads.WithDirRunner(run)}
	cache.seatRead = seatRead
	seats, err := dashSeats(townRoot, nil, true, cache, gtevents.NewDispatchReader(townRoot), fakeSessionLister{}, nil)
	if err != nil || len(seats) != 1 || seats[0].Name != "nux" {
		t.Fatalf("dashSeats = %+v, %v; want the one nux seat", seats, err)
	}
	return seats[0]
}

// TestAgentBeadRetireDashboardSilent: a silent intent record shows no state or
// work from its agent bead, and the seat read is given nil bead fields so no
// bead can answer for it. The stub answers a silent record the way the real
// read does, falling back to the bead fields it was handed, so a row built from
// the bead fails both assertions.
func TestAgentBeadRetireDashboardSilent(t *testing.T) {
	t.Parallel()
	var gotBeadFields *beads.AgentFields
	seat := beadRetirePoll(t, func(_, _, _ string, beadFields *beads.AgentFields) (*beads.AgentFields, error) {
		gotBeadFields = beadFields
		return beadFields, nil
	}, "agent_state: done\nhook_bead: gt-bead-work\ncleanup_status: has_uncommitted\nbranch: bead-branch")
	if gotBeadFields != nil {
		t.Errorf("seat read got bead fields %+v, want nil: a bead must not answer a silent record", gotBeadFields)
	}
	if seat.Issue != nil {
		t.Errorf("silent seat holds %q, want no work from the bead's hook", seat.Issue.ID)
	}
	if seat.Item.State == polecat.StateDone || seat.Item.CleanupStatus == "has_uncommitted" || seat.Item.Branch == "bead-branch" {
		t.Errorf("silent seat = state %q cleanup %q branch %q, want nothing from the bead",
			seat.Item.State, seat.Item.CleanupStatus, seat.Item.Branch)
	}
}

// TestAgentBeadRetireDashboardReadError: a failed seat read is handled as the
// file handles its other read errors, never answered from a bead.
func TestAgentBeadRetireDashboardReadError(t *testing.T) {
	t.Parallel()
	var gotBeadFields *beads.AgentFields
	seat := beadRetirePoll(t, func(_, _, _ string, beadFields *beads.AgentFields) (*beads.AgentFields, error) {
		gotBeadFields = beadFields
		return nil, errors.New("reading its intent facts: unreadable")
	}, "agent_state: done\nhook_bead: gt-bead-work")
	if gotBeadFields != nil {
		t.Errorf("seat read got bead fields %+v, want nil: a failed read is never answered from a bead", gotBeadFields)
	}
	if seat.Item.Disposition.Reason != "active-work" {
		t.Errorf("row reason %q, want active-work: a failed read gets this file's read-error handling", seat.Item.Disposition.Reason)
	}
	if seat.Issue != nil {
		t.Errorf("failed-read seat holds %q, want no work from the bead's hook", seat.Issue.ID)
	}
	if seat.Item.State == polecat.StateDone {
		t.Errorf("failed-read seat reads done, want no state from the bead")
	}
}
