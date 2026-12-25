package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/dashboard"
	gtevents "github.com/steveyegge/gastown/internal/events"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/landings"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/session"
)

func dashItem(state polecat.State, d polecat.WorkstateDisposition) polecatInventoryItem {
	return polecatInventoryItem{State: state, Disposition: d}
}

func TestDashPolecatStateFollowsTheInventory(t *testing.T) {
	t.Parallel()
	parked := polecat.WorkstateDisposition{ReuseStatus: polecat.WorkstateReuseStatusParked}
	recovery := polecat.WorkstateDisposition{NeedsRecovery: true, Reason: "has_unpushed"}
	for name, c := range map[string]struct {
		item   polecatInventoryItem
		work   bool
		ready  bool
		labels []string
		want   string
	}{
		"working":     {dashItem(polecat.StateWorking, polecat.WorkstateDisposition{}), true, false, nil, dashboard.StateWorking},
		"submitted":   {dashItem(polecat.StateSubmitted, polecat.WorkstateDisposition{}), true, false, nil, dashboard.StateQueued},
		"queue says":  {dashItem(polecat.StateWorking, polecat.WorkstateDisposition{}), true, true, nil, dashboard.StateQueued},
		"spawning":    {dashItem(polecat.StateSpawning, polecat.WorkstateDisposition{}), true, false, nil, dashboard.StateSpawning},
		"stalled":     {dashItem(polecat.StateStalled, polecat.WorkstateDisposition{}), true, false, nil, dashboard.StateStalled},
		"review":      {dashItem(polecat.StateReviewNeeded, polecat.WorkstateDisposition{}), false, false, nil, dashboard.StateReviewNeeded},
		"human":       {dashItem(polecat.StateWorking, polecat.WorkstateDisposition{}), true, true, []string{"gt:needs-human"}, dashboard.StateNeedsHuman},
		"overseer":    {dashItem(polecat.StateWorking, polecat.WorkstateDisposition{}), true, true, []string{"gt:needs-overseer"}, dashboard.StateNeedsOverseer},
		"operator":    {dashItem(polecat.StateWorking, polecat.WorkstateDisposition{}), true, true, []string{"gt:needs-operator"}, dashboard.StateNeedsOperator},
		"parked":      {dashItem(polecat.StateIdle, parked), false, false, nil, dashboard.StateParked},
		"recovery":    {dashItem(polecat.StateIdle, recovery), false, false, nil, dashboard.StateRecovery},
		"idle":        {dashItem(polecat.StateIdle, polecat.WorkstateDisposition{Reusable: true}), false, false, nil, dashboard.StateIdle},
		"done":        {dashItem(polecat.StateDone, polecat.WorkstateDisposition{Reusable: true}), false, false, nil, dashboard.StateIdle},
		"label no wk": {dashItem(polecat.StateIdle, polecat.WorkstateDisposition{}), false, false, []string{"needs-human"}, dashboard.StateIdle},
	} {
		got, _ := dashPolecatState(c.item, c.work, c.ready, c.labels)
		if got != c.want {
			t.Errorf("%s: state = %q, want %q", name, got, c.want)
		}
	}
}

// The row says which person must act: a bead labeled needs-overseer or
// needs-operator reads as that label with its own text rather than as
// needs-human, and a bead carrying two of the labels reads as the first step,
// the overseer's (gt-slmaz).
func TestNeedsOverseerDashPolecatStateNamesThePersonLabel(t *testing.T) {
	t.Parallel()
	working := dashItem(polecat.StateWorking, polecat.WorkstateDisposition{})
	for _, tc := range []struct {
		name   string
		labels []string
		want   string
		reason string
	}{
		{"the old label", []string{"gt:needs-human"}, dashboard.StateNeedsHuman, "the bead is labeled needs-human"},
		{"the overseer", []string{"gt:needs-overseer"}, dashboard.StateNeedsOverseer, "the bead is labeled needs-overseer"},
		{"the operator", []string{"gt:needs-operator"}, dashboard.StateNeedsOperator, "the bead is labeled needs-operator"},
		{"the bare spellings", []string{"needs-operator"}, dashboard.StateNeedsOperator, "the bead is labeled needs-operator"},
		{"two labels read as the overseer's step", []string{"gt:needs-human", "gt:needs-operator", "gt:needs-overseer"},
			dashboard.StateNeedsOverseer, "the bead is labeled needs-overseer"},
	} {
		got, reason := dashPolecatState(working, true, false, tc.labels)
		if got != tc.want || reason != tc.reason {
			t.Errorf("%s: %q %q, want %q %q", tc.name, got, reason, tc.want, tc.reason)
		}
	}
}

// A seat inside its spawn grace is still starting: its git facts come from a
// host worktree that may be a leftover of an earlier run, so a dirty worktree
// does not make it recovery until the grace has passed (gt-915m14).
func TestDashPolecatStateInsideSpawnGrace(t *testing.T) {
	t.Parallel()
	dirty := polecat.WorkstateDisposition{NeedsRecovery: true, Reason: "git-dirty"}
	parked := polecat.WorkstateDisposition{ReuseStatus: polecat.WorkstateReuseStatusParked}
	spawning := func(d polecat.WorkstateDisposition) polecatInventoryItem {
		item := dashItem(polecat.StateIdle, d)
		item.Spawning = true
		return item
	}
	for _, tc := range []struct {
		name   string
		item   polecatInventoryItem
		work   bool
		ready  bool
		labels []string
		want   string
		reason string
	}{
		{"dirty worktree inside grace reads spawning", spawning(dirty), true, false, nil,
			dashboard.StateSpawning, "inside its spawn grace"},
		{"dirty worktree past grace reads recovery", dashItem(polecat.StateIdle, dirty), true, false, nil,
			dashboard.StateRecovery, "git-dirty"},
		{"overseer label inside grace reads needs-overseer", spawning(dirty), true, false, []string{"needs-overseer"},
			dashboard.StateNeedsOverseer, "the bead is labeled needs-overseer"},
		{"queued bead inside grace reads queued", spawning(dirty), true, true, nil,
			dashboard.StateQueued, "submitted for landing"},
		{"parked inside grace reads parked", spawning(parked), true, false, nil,
			dashboard.StateParked, ""},
	} {
		got, reason := dashPolecatState(tc.item, tc.work, tc.ready, tc.labels)
		if got != tc.want || reason != tc.reason {
			t.Errorf("%s: %q %q, want %q %q", tc.name, got, reason, tc.want, tc.reason)
		}
	}
}

// TestDashPolecatStateUnmeasured: a finished seat whose recorded cleanup_status
// is missing reads recovery, and when no live probe measured its git state the
// row says so and names the command that reads it live instead of repeating the
// bare cleanup-unknown hint. A seat a live probe measured keeps its own reason
// (gt-bk2wkh).
func TestDashPolecatStateUnmeasured(t *testing.T) {
	t.Parallel()
	// A done seat with no assigned work reaches the cleanup-status predicate;
	// an empty CleanupStatus is the missing record the rule is about.
	done := func(cleanup string) *beads.AgentFields {
		return &beads.AgentFields{AgentState: string(beads.AgentStateDone), CleanupStatus: cleanup}
	}
	probing := func(s polecat.LiveGitState) polecatInventoryEnv {
		return polecatInventoryEnv{
			WorktreePath: filepath.Join("/rig", "polecats", "topaz", "gastown"),
			probe:        func(string, bool) polecat.LiveGitState { return s },
		}
	}
	const notMeasured = "git state not measured ("
	for _, tc := range []struct {
		name   string
		fields *beads.AgentFields
		env    polecatInventoryEnv
		state  string
		reason string // "" means the unmeasured text must not appear
	}{
		{
			name:   "no worktree path to probe",
			fields: done(""),
			state:  dashboard.StateRecovery,
			reason: notMeasured + "no worktree path to probe); gt polecat check-recovery gastown/topaz reads it live",
		},
		{
			name:   "a failed probe names its cause",
			fields: done(""),
			env:    probing(polecat.LiveGitState{Source: polecat.GitStateSourceUnknown, FailedReason: "git_state=unknown: rev-parse failed"}),
			state:  dashboard.StateRecovery,
			reason: notMeasured + "git_state=unknown: rev-parse failed); gt polecat check-recovery gastown/topaz reads it live",
		},
		{
			name:   "a live clean probe is reusable",
			fields: done(""),
			env:    probing(polecat.LiveGitState{Source: polecat.GitStateSourceLive}),
			state:  dashboard.StateIdle,
		},
		{
			name:   "a measured dirty seat keeps git-dirty",
			fields: done(string(polecat.CleanupClean)),
			env:    probing(polecat.LiveGitState{Source: polecat.GitStateSourceLive, Dirty: true}),
			state:  dashboard.StateRecovery,
			reason: "git-dirty",
		},
		{
			name:   "a measured seat keeps cleanup-unknown",
			fields: done(""),
			env:    probing(polecat.LiveGitState{Source: polecat.GitStateSourceLive, Dirty: true}),
			state:  dashboard.StateRecovery,
			reason: "cleanup-unknown",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			item := buildPolecatInventoryItem("gastown", "topaz", tc.fields, nil, polecatSessionSet{}, tc.env)
			state, reason := dashPolecatState(item, false, false, nil)
			if state != tc.state {
				t.Fatalf("state = %q, want %q (disposition %+v)", state, tc.state, item.Disposition)
			}
			switch {
			case tc.reason == "":
				if strings.Contains(reason, notMeasured) {
					t.Errorf("reason = %q; a measured reusable seat must not read as unmeasured", reason)
				}
			case reason != tc.reason:
				t.Errorf("reason = %q, want %q", reason, tc.reason)
			}
		})
	}
}

func TestBuildDashPolecats(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 18, 0, 0, 0, time.UTC)
	cap1 := polecat.WorkstateDisposition{CountsTowardCapacity: true}
	seats := []dashSeat{
		{Rig: "gastown", Name: "free", Session: "gt-free", Item: dashItem(polecat.StateIdle, polecat.WorkstateDisposition{Reusable: true})},
		{Rig: "gastown", Name: "stalled", Session: "gt-stalled", Item: dashItem(polecat.StateStalled, cap1), Issue: &beads.Issue{ID: "gt-2", Title: "two", Priority: 1}},
		{Rig: "gastown", Name: "working", Session: "gt-working", Item: dashItem(polecat.StateWorking, cap1), Issue: &beads.Issue{ID: "gt-1", Title: "one", Priority: 2, Labels: []string{"gt:deferred", "noise"}}},
	}
	rec := func(name, verdict string, score float64, ago time.Duration) omRecord {
		return omRecord{Record: landings.Record{Rig: "gastown", Branch: "polecat/" + name + "/gt-x+abc", OMVerdict: verdict, OMScore: score, LandedAt: now.Add(-ago)}}
	}
	pcs := buildDashPolecats(dashPolecatInputs{
		Now: now, Seats: seats, SessionsKnown: true,
		Sessions: map[string]time.Time{"gt-working": now.Add(-time.Minute)},
		Records: []omRecord{
			rec("working", "approve", 0.8, time.Hour), rec("working", "approve", 0.6, 2*time.Hour),
			rec("working", "error:om did not run", 0, 3*time.Hour), rec("working", "approve", 0.9, 48*time.Hour),
		},
	})
	if len(pcs) != 3 || pcs[0].Name != "stalled" || pcs[1].Name != "working" || pcs[2].Name != "free" {
		t.Fatalf("order = %+v (what needs a look first, idle last)", pcs)
	}
	w := pcs[1]
	if w.Bead != "gt-1" || w.Title != "one" || w.Priority == nil || *w.Priority != 2 || !w.HasSession || !w.CountsTowardCapacity {
		t.Errorf("working = %+v", w)
	}
	if len(w.Labels) != 1 || w.Labels[0] != "deferred" {
		t.Errorf("labels = %v (only badge-worthy labels, without the gt: prefix)", w.Labels)
	}
	if w.Landed24h != 3 || w.Approved24h != 2 || w.AvgScore24h == nil || *w.AvgScore24h < 0.699 || *w.AvgScore24h > 0.701 {
		t.Errorf("record = landed %d approved %d score %v (a 48h-old landing must not count)", w.Landed24h, w.Approved24h, w.AvgScore24h)
	}
	if pcs[0].HasSession || pcs[2].Bead != "" || pcs[2].CountsTowardCapacity {
		t.Errorf("stalled/free = %+v / %+v", pcs[0], pcs[2])
	}
}

// TestBuildDashPolecatsCapsTheBeadDescription: a seat row carries the bead's
// description cut at dashboard.DescriptionCap characters (counted as runes, so
// a multibyte description is not cut mid-character), trimmed, and a bead with
// none carries none (gt-kk6gb). The description comes off the issue the seat
// already holds, so the row costs no read of its own.
func TestBuildDashPolecatsCapsTheBeadDescription(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 15, 18, 0, 0, 0, time.UTC)
	cap1 := polecat.WorkstateDisposition{CountsTowardCapacity: true}
	seat := func(name, desc string) dashSeat {
		return dashSeat{Rig: "gastown", Name: name, Item: dashItem(polecat.StateWorking, cap1), Issue: &beads.Issue{ID: "gt-" + name, Title: "t", Description: desc}}
	}
	long := strings.Repeat("é", dashboard.DescriptionCap+250)
	pcs := buildDashPolecats(dashPolecatInputs{Now: now, SessionsKnown: true, Seats: []dashSeat{
		seat("long", long), seat("exact", strings.Repeat("a", dashboard.DescriptionCap)),
		seat("padded", "\n  short one \n"), seat("none", ""),
	}})
	got := map[string]string{}
	for _, p := range pcs {
		got[p.Name] = p.Description
	}
	if n := len([]rune(got["long"])); n != dashboard.DescriptionCap || !strings.HasSuffix(got["long"], "…") {
		t.Errorf("a long description is %d characters ending %q, want exactly %d ending in an ellipsis", n, got["long"][len(got["long"])-3:], dashboard.DescriptionCap)
	}
	if got["exact"] != strings.Repeat("a", dashboard.DescriptionCap) {
		t.Errorf("a description of exactly the cap must pass whole, got %d characters", len(got["exact"]))
	}
	if got["padded"] != "short one" {
		t.Errorf("a padded description = %q, want it trimmed", got["padded"])
	}
	if got["none"] != "" {
		t.Errorf("a bead with no description carries %q", got["none"])
	}
}

// reworkRows builds the seat's row from the issue the poll read for it.
func reworkRows(issue *beads.Issue) []dashboard.Polecat {
	seat := dashSeat{Rig: "gastown", Name: "rework", Session: "gt-rework", Issue: issue, Item: dashItem(polecat.StateWorking, polecat.WorkstateDisposition{CountsTowardCapacity: true})}
	return buildDashPolecats(dashPolecatInputs{Now: time.Date(2026, 11, 20, 18, 0, 0, 0, time.UTC), SessionsKnown: true, Seats: []dashSeat{seat}})
}

// A seat's row carries how many times its bead was refused for review (gt-k9s5lv).
func TestPolecatRowReworkCountsRejections(t *testing.T) {
	t.Parallel()
	rejection := func(attempt int) string {
		return land.FormatRejectionNote(land.RejectionNote{Attempt: attempt, Kind: string(land.RejectReview), Reason: "one finding"})
	}
	for _, tc := range []struct {
		name, notes string
		want        int
	}{
		{"two review rejections", rejection(1) + "\n" + rejection(2), 2},
		{"no rejection", "a note the dispatcher wrote", 0},
	} {
		// The notes live only on the listing issue; the row is built from what the poll read.
		bd := &countingBeads{listing: []*beads.Issue{{ID: "gt-x", Status: string(beads.IssueStatusHooked), Assignee: "gastown/polecats/rework", Notes: tc.notes}}}
		active, err := listActivePolecatWorkByName(bd, "gastown", map[string]string{"rework": "gt-x"})
		if err != nil || active["rework"] == nil || active["rework"].Notes != tc.notes {
			t.Fatalf("%s: seat read = %+v, err = %v; want the issue with its notes", tc.name, active["rework"], err)
		}
		got := reworkRows(active["rework"])
		if len(got) != 1 || got[0].RejectCount != tc.want {
			t.Errorf("%s: rows = %+v, want one with RejectCount %d", tc.name, got, tc.want)
		}
	}
}

// A seat whose bead was not read keeps its row and an empty count; a failing
// listing returns the poll's error instead (gt-k9s5lv). Inputs are built: (a)
// an unlisted hook, (b) notes with a quoted cut-off header, (c) a failing listing.
func TestPolecatRowReworkUnreadableNotes(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, hook string
		bd         *countingBeads
		wantErr    bool
	}{
		{"(a) missing bead record", "gt-gone", &countingBeads{}, false},
		{"(b) garbled notes", "gt-x", &countingBeads{listing: []*beads.Issue{{ID: "gt-x", Status: string(beads.IssueStatusHooked), Assignee: "gastown/polecats/rework", Notes: "\x00 junk quoting \"MERGE REJECTION (attempt\" mid-line\n\xff junk"}}}, false},
		{"(c) failing listing", "gt-x", &countingBeads{listErr: fmt.Errorf("store down")}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			active, err := listActivePolecatWorkByName(tc.bd, "gastown", map[string]string{"rework": tc.hook})
			if err != nil && !tc.wantErr {
				t.Fatalf("listActivePolecatWorkByName: %v", err)
			}
			if err == nil && tc.wantErr {
				t.Fatal("failing listing: listActivePolecatWorkByName returned no error")
			}
			if tc.wantErr {
				return
			}
			got := reworkRows(active["rework"])
			if len(got) != 1 || got[0].Name != "rework" || got[0].RejectCount != 0 {
				t.Errorf("rows = %+v, want the seat's row with an empty count", got)
			}
		})
	}
}

// countingBeads counts the reads a seat's work costs. It embeds a nil
// beads.Client, so any read it does not count (Show, List, ...) panics the
// test rather than passing unnoticed.
type countingBeads struct {
	beads.Client
	listing      []*beads.Issue
	listErr      error
	listCalls    int
	showMultiple int
}

func (c *countingBeads) ListIssueStatuses(...beads.IssueStatus) ([]*beads.Issue, error) {
	c.listCalls++
	return c.listing, c.listErr
}

func (c *countingBeads) ShowMultiple([]string) (map[string]*beads.Issue, error) {
	c.showMultiple++
	return nil, nil
}

// TestSeatDescriptionCostsNoBeadRead: the description a seat row carries rides
// on the issue the rig's one listing already returned, so adding a seat adds no
// bd read per poll, and building the rows reads nothing (gt-kk6gb).
func TestSeatDescriptionCostsNoBeadRead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 15, 18, 0, 0, 0, time.UTC)
	names := []string{"agate", "amber", "onyx"}
	bd := &countingBeads{}
	hooks := map[string]string{}
	for _, n := range names {
		id := "gt-" + n
		bd.listing = append(bd.listing, &beads.Issue{ID: id, Title: n, Description: "about " + n,
			Status: string(beads.IssueStatusHooked), Assignee: "gastown/polecats/" + n})
		hooks[n] = id
	}
	active, err := listActivePolecatWorkByName(bd, "gastown", hooks)
	if err != nil {
		t.Fatalf("listActivePolecatWorkByName: %v", err)
	}
	if bd.listCalls != 1 || bd.showMultiple != 0 {
		t.Fatalf("reads for %d seats = %d listing, %d routed; want one listing and no per-seat read", len(names), bd.listCalls, bd.showMultiple)
	}
	cap1 := polecat.WorkstateDisposition{CountsTowardCapacity: true}
	var seats []dashSeat
	for _, n := range names {
		seats = append(seats, dashSeat{Rig: "gastown", Name: n, Item: dashItem(polecat.StateWorking, cap1), Issue: active[n]})
	}
	for _, p := range buildDashPolecats(dashPolecatInputs{Now: now, SessionsKnown: true, Seats: seats}) {
		if want := "about " + p.Name; p.Description != want {
			t.Errorf("%s: description = %q, want %q from the listing", p.Name, p.Description, want)
		}
	}
	if bd.listCalls != 1 || bd.showMultiple != 0 {
		t.Errorf("building the rows read beads again: %d listing, %d routed", bd.listCalls, bd.showMultiple)
	}
}

func TestDashBadgeLabels(t *testing.T) {
	t.Parallel()
	got := dashBadgeLabels([]string{"gt:ready-to-land", "needs-human", "gt:deferred", "bug"})
	if len(got) != 2 || got[0] != "needs-human" || got[1] != "deferred" {
		t.Errorf("badges = %v", got)
	}
}

func TestDashSeatCacheReusesUntilKeyOrTTLChanges(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 18, 0, 0, 0, time.UTC)
	c := newDashSeatCache()
	c.now = func() time.Time { return now }
	item := polecatInventoryItem{Name: "agate"}
	if _, ok := c.get("gastown/agate", "k1"); ok {
		t.Fatal("an empty cache hit")
	}
	c.put("gastown/agate", "k1", item)
	if got, ok := c.get("gastown/agate", "k1"); !ok || got.Name != "agate" {
		t.Fatalf("same key missed: %+v %v", got, ok)
	}
	if _, ok := c.get("gastown/agate", "k2"); ok {
		t.Error("a changed record, work or session must re-classify")
	}
	now = now.Add(5 * time.Minute)
	if _, ok := c.get("gastown/agate", "k1"); ok {
		t.Error("an entry past its ttl must re-classify")
	}
}

// A failed tmux read leaves the session list empty by failure, not by fact. A
// polecat with work and no session must then read unknown, never stalled: a
// stalled polecat is a red alert, and a monitor must not raise one on a read
// that did not work.
func TestFailedTmuxReadIsUnknownNotStalled(t *testing.T) {
	t.Parallel()
	seat := dashSeat{Rig: "gastown", Name: "busy", Session: "gt-busy",
		Item:  dashItem(polecat.StateStalled, polecat.WorkstateDisposition{CountsTowardCapacity: true}),
		Issue: &beads.Issue{ID: "gt-1", Title: "one"}}
	got := buildDashPolecats(dashPolecatInputs{Now: time.Now(), Seats: []dashSeat{seat}, SessionsKnown: false})
	if got[0].State != dashboard.StateUnknown {
		t.Errorf("unreadable tmux: state = %q, want unknown", got[0].State)
	}
	// With the read working, the same polecat and an empty session list is a
	// real stall: no tmux server means no session.
	got = buildDashPolecats(dashPolecatInputs{Now: time.Now(), Seats: []dashSeat{seat}, SessionsKnown: true})
	if got[0].State != dashboard.StateStalled {
		t.Errorf("readable tmux with no session: state = %q, want stalled", got[0].State)
	}
}

func TestDashSeatKeyChangesWhenTheSpawnGraceEnds(t *testing.T) {
	t.Parallel()
	updated := time.Date(2026, 10, 3, 18, 0, 0, 0, time.UTC)
	grace := 2 * time.Minute
	inside := dashSeatKey(updated, updated.Add(time.Minute), grace, "gt-1", false)
	outside := dashSeatKey(updated, updated.Add(3*time.Minute), grace, "gt-1", false)
	if inside == outside {
		t.Error("the key must change when the polecat leaves its spawn grace, or 'spawning' outlives the grace until the ttl")
	}
	if dashSeatKey(updated, updated.Add(time.Minute), grace, "gt-1", false) != inside {
		t.Error("the key must be stable while nothing changed")
	}
	if dashSeatKey(updated, updated.Add(time.Minute), grace, "gt-1", true) == inside {
		t.Error("a session coming up must change the key")
	}
}

// A sandboxed seat's session lives inside its sandbox, so the host tmux never
// lists it. The table classifies seats from the registry's names too — the
// answer gt polecat list reads — or every live sandbox seat reads sessionless
// and shows stalled (gt-43k7c). A seat the patrol has recorded dead leaves
// that answer.
func TestDashSeatSessionsCountsTheSandboxRegistry(t *testing.T) {
	t.Parallel()
	reg := session.NewPrefixRegistry()
	reg.Register("gt", "gastown")
	host := newPolecatSessionSet(reg, []string{"gt-agate"})
	dead := func(_ string, _ string, polecatName string) bool { return polecatName == "zombie" }
	got := dashSeatSessions(host, reg, []string{"gt-ember", "gt-zombie"}, dead)
	if _, ok := got.session("gastown", "agate"); !ok {
		t.Error("the host's own session left the set")
	}
	if entry, ok := got.session("gastown", "ember"); !ok || entry.Name != "gt-ember" {
		t.Errorf("a registry-listed sandbox seat = %+v %v, want it live", entry, ok)
	}
	if _, ok := got.session("gastown", "zombie"); ok {
		t.Error("a seat the patrol recorded dead must not read as running")
	}
}

// A sandbox seat is never shown stalled on the host tmux's silence: a live one
// is working at any age, one the patrol has not sampled yet is starting, and
// only the town's own answer of "not running" reads stalled (gt-43k7c).
func TestBuildDashPolecatsSandboxSeatLiveness(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 25, 8, 37, 0, 0, time.UTC)
	cap1 := polecat.WorkstateDisposition{CountsTowardCapacity: true}
	tests := []struct {
		name       string
		state      polecat.State
		live       bool // the town's session list has the seat
		sandbox    dashSandboxSeat
		noWork     bool
		want       string
		wantReason string
	}{
		{"live sandbox seat slung 8m ago", polecat.StateWorking, true, dashSandboxSeat{Seat: true}, false,
			dashboard.StateWorking, ""},
		{"no liveness sample yet", polecat.StateStalled, false, dashSandboxSeat{Seat: true}, false,
			dashboard.StateSpawning, "sandbox seat starting: no liveness sample yet"},
		{"sampled, not running", polecat.StateStalled, false, dashSandboxSeat{Seat: true, Sampled: true}, false,
			dashboard.StateStalled, "assigned work and no live session"},
		{"sandbox seat with no work", polecat.StateIdle, false, dashSandboxSeat{Seat: true}, true,
			dashboard.StateIdle, ""},
		{"host seat unchanged", polecat.StateStalled, false, dashSandboxSeat{}, false,
			dashboard.StateStalled, "assigned work and no live session"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			item := dashItem(tt.state, cap1)
			item.SessionRunning = tt.live
			s := dashSeat{Rig: "gastown", Name: "ember", Session: "gt-ember", Item: item,
				Issue: &beads.Issue{ID: "gt-1", Title: "one"}, Sandbox: tt.sandbox,
				HookedAt: now.Add(-8 * time.Minute)}
			if tt.noWork {
				s.Issue = nil
			}
			got := buildDashPolecats(dashPolecatInputs{Now: now, SessionsKnown: true, Seats: []dashSeat{s}})
			if len(got) != 1 {
				t.Fatalf("rows = %d, want 1", len(got))
			}
			if got[0].State != tt.want || got[0].Reason != tt.wantReason {
				t.Errorf("state = %q (%q), want %q (%q)", got[0].State, got[0].Reason, tt.want, tt.wantReason)
			}
			if wantSession := tt.live && !tt.noWork; wantSession != got[0].HasSession {
				t.Errorf("HasSession = %v, want %v", got[0].HasSession, wantSession)
			}
			if tt.live && got[0].LastActive != nil {
				t.Error("a session the host tmux cannot clock must carry no last-active time")
			}
		})
	}
}

// A running sandbox seat's last activity is its session heartbeat, so the quiet
// warning can fire for the seats that do the work. Without a heartbeat it stays
// unknown, and a seat not running is never clocked by one (gt-09j5gz). The row
// names the heartbeat as LastActiveBy so the page does not read the time as its
// session's last output; a tmux-clocked seat keeps the label empty (gt-stfbdl).
func TestBuildDashPolecatsSandboxActivity(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	beat := now.Add(-20 * time.Minute)
	tmuxAt := now.Add(-time.Minute)
	cap1 := polecat.WorkstateDisposition{CountsTowardCapacity: true}
	tests := []struct {
		name      string
		live      bool // the seat's session is running (the item's SessionRunning)
		beats     map[string]time.Time
		sessions  map[string]time.Time // the host tmux's clock for the seat's session
		wantSess  bool
		wantAfter time.Time // the LastActive the row carries; zero means nil
		wantBy    string    // the clock LastActive came from
	}{
		{"running seat with a heartbeat is clocked by it", true, map[string]time.Time{"gt-ember": beat}, nil, true, beat, "heartbeat"},
		{"running seat without a heartbeat entry is unclocked", true, map[string]time.Time{"gt-other": beat}, nil, true, time.Time{}, ""},
		{"running seat with a zero heartbeat is unclocked", true, map[string]time.Time{"gt-ember": {}}, nil, true, time.Time{}, ""},
		{"seat not running gets no heartbeat clock", false, map[string]time.Time{"gt-ember": beat}, nil, false, time.Time{}, ""},
		{"seat the host tmux clocks keeps its time and no beat label", true, map[string]time.Time{"gt-ember": beat}, map[string]time.Time{"gt-ember": tmuxAt}, true, tmuxAt, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			item := dashItem(polecat.StateStalled, cap1)
			item.SessionRunning = tt.live
			s := dashSeat{Rig: "gastown", Name: "ember", Session: "gt-ember", Item: item,
				Issue: &beads.Issue{ID: "gt-1", Title: "one"}, Sandbox: dashSandboxSeat{Seat: true, Sampled: true},
				HookedAt: now.Add(-8 * time.Minute)}
			got := buildDashPolecats(dashPolecatInputs{Now: now, SessionsKnown: true, Seats: []dashSeat{s},
				Heartbeats: tt.beats, Sessions: tt.sessions})
			if len(got) != 1 {
				t.Fatalf("rows = %d, want 1", len(got))
			}
			if got[0].HasSession != tt.wantSess {
				t.Errorf("HasSession = %v, want %v", got[0].HasSession, tt.wantSess)
			}
			switch {
			case tt.wantAfter.IsZero() && got[0].LastActive != nil:
				t.Errorf("LastActive = %v, want nil", *got[0].LastActive)
			case !tt.wantAfter.IsZero() && (got[0].LastActive == nil || !got[0].LastActive.Equal(tt.wantAfter)):
				t.Errorf("LastActive = %v, want %v", got[0].LastActive, tt.wantAfter)
			}
			if got[0].LastActiveBy != tt.wantBy {
				t.Errorf("LastActiveBy = %q, want %q", got[0].LastActiveBy, tt.wantBy)
			}
		})
	}
}

// The host tmux's clock beats a heartbeat for the same seat: a seat tmux lists
// keeps the time tmux reports (gt-09j5gz).
func TestBuildDashPolecatsTmuxTimeWins(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	tmuxAt := now.Add(-time.Minute)
	beat := now.Add(-20 * time.Minute)
	item := dashItem(polecat.StateWorking, polecat.WorkstateDisposition{CountsTowardCapacity: true})
	item.SessionRunning = true
	s := dashSeat{Rig: "gastown", Name: "ember", Session: "gt-ember", Item: item,
		Issue: &beads.Issue{ID: "gt-1", Title: "one"}}
	got := buildDashPolecats(dashPolecatInputs{Now: now, SessionsKnown: true, Seats: []dashSeat{s},
		Sessions:   map[string]time.Time{"gt-ember": tmuxAt},
		Heartbeats: map[string]time.Time{"gt-ember": beat}})
	if len(got) != 1 || got[0].LastActive == nil || !got[0].LastActive.Equal(tmuxAt) {
		t.Fatalf("row = %+v, want LastActive = the tmux time %v", got, tmuxAt)
	}
	if got[0].LastActiveBy != "" {
		t.Errorf("LastActiveBy = %q, want empty for a tmux clock", got[0].LastActiveBy)
	}
}

// The dashboard reads a running seat's heartbeat through the injected reader,
// and the row takes it as the seat's last activity. The town is a temp dir and
// the heartbeat is never read from disk (gt-09j5gz).
func TestDashboardPolecatsReadsHeartbeats(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	beat := time.Date(2026, 11, 26, 8, 40, 0, 0, time.UTC)
	var askedTown, askedSession string
	readers := dashPolecatReaders{
		seats: func(_ string, _ []string, _ bool, _ *dashSeatCache, _ *gtevents.DispatchReader, _ sessionLister) ([]dashSeat, error) {
			item := dashItem(polecat.StateStalled, polecat.WorkstateDisposition{CountsTowardCapacity: true})
			item.SessionRunning = true
			return []dashSeat{{Rig: "gastown", Name: "ember", Session: "gt-ember", Item: item,
				Sandbox: dashSandboxSeat{Seat: true, Sampled: true}}}, nil
		},
		readHeartbeat: func(townRoot, session string) *polecat.SessionHeartbeat {
			askedTown, askedSession = townRoot, session
			return &polecat.SessionHeartbeat{Timestamp: beat}
		},
	}
	var s dashboard.Summary
	dashboardPolecatsWith(readers, &s, town, nil, nil, true, nil, newDashLandings(town), newDashSeatCache(), gtevents.NewDispatchReader(town), fakeSessionLister{})
	if askedTown != town || askedSession != "gt-ember" {
		t.Errorf("heartbeat read for (%q, %q), want (%q, %q)", askedTown, askedSession, town, "gt-ember")
	}
	if len(s.Polecats) != 1 || s.Polecats[0].LastActive == nil || !s.Polecats[0].LastActive.Equal(beat) {
		t.Fatalf("polecats = %+v, want the one seat clocked by its heartbeat %v", s.Polecats, beat)
	}
}

// Only a running seat the host tmux does not clock is read. A seat that is not
// running and a seat tmux clocks cost no read. A seat whose heartbeat does not
// read keeps an unknown last activity, never a zero one (gt-09j5gz).
func TestDashboardPolecatsReadsHeartbeatsOnlyForSandboxSeats(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	beat := now.Add(-20 * time.Minute)
	tmuxAt := now.Add(-time.Minute)
	seat := func(name string, live bool) dashSeat {
		item := dashItem(polecat.StateStalled, polecat.WorkstateDisposition{CountsTowardCapacity: true})
		item.SessionRunning = live
		return dashSeat{Rig: "gastown", Name: name, Session: "gt-" + name, Item: item,
			Sandbox: dashSandboxSeat{Seat: true, Sampled: true}}
	}
	asked := map[string]bool{}
	readers := dashPolecatReaders{
		seats: func(_ string, _ []string, _ bool, _ *dashSeatCache, _ *gtevents.DispatchReader, _ sessionLister) ([]dashSeat, error) {
			return []dashSeat{
				seat("ember", true),  // running, tmux does not clock it: read, has a heartbeat
				seat("cinder", true), // running, tmux does not clock it: read, no heartbeat
				seat("quill", false), // not running: not read
				seat("forge", true),  // running, tmux clocks it: not read
			}, nil
		},
		readHeartbeat: func(_, session string) *polecat.SessionHeartbeat {
			asked[session] = true
			if session == "gt-ember" {
				return &polecat.SessionHeartbeat{Timestamp: beat}
			}
			return nil
		},
	}
	var s dashboard.Summary
	dashboardPolecatsWith(readers, &s, town, nil, map[string]time.Time{"gt-forge": tmuxAt}, true, nil, newDashLandings(town), newDashSeatCache(), gtevents.NewDispatchReader(town), fakeSessionLister{})
	if len(asked) != 2 || !asked["gt-ember"] || !asked["gt-cinder"] {
		t.Fatalf("heartbeats read for %v, want exactly gt-ember and gt-cinder", asked)
	}
	rows := map[string]dashboard.Polecat{}
	for _, p := range s.Polecats {
		rows[p.Name] = p
	}
	if len(rows) != 4 {
		t.Fatalf("rows = %+v, want all four seats", s.Polecats)
	}
	if got := rows["ember"].LastActive; got == nil || !got.Equal(beat) {
		t.Errorf("ember LastActive = %v, want its heartbeat %v", got, beat)
	}
	if got := rows["ember"].LastActiveBy; got != "heartbeat" {
		t.Errorf("ember LastActiveBy = %q, want heartbeat", got)
	}
	if got := rows["cinder"].LastActive; got != nil {
		t.Errorf("cinder LastActive = %v, want nil without a heartbeat", *got)
	}
	if got := rows["forge"].LastActive; got == nil || !got.Equal(tmuxAt) {
		t.Errorf("forge LastActive = %v, want the tmux time %v", got, tmuxAt)
	}
	if got := rows["forge"].LastActiveBy; got != "" {
		t.Errorf("forge LastActiveBy = %q, want empty for a tmux clock", got)
	}
	if got := rows["quill"].LastActive; got != nil {
		t.Errorf("quill LastActive = %v, want nil for a seat not running", *got)
	}
}

// The Age column's clock is the bead's first dispatch across seats, which the
// overrun guard judges too, so the two readings cannot disagree (gt-tzbtf). An
// unreadable event log is an error, not a town where no bead was ever
// dispatched.
func TestDashDispatchesReadTheBeadsFirstDispatch(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	line := func(ts, typ, bead, target string) string {
		return fmt.Sprintf(`{"ts":%q,"source":"gt","type":%q,"actor":"x","payload":{"bead":%q,"target":%q}}`, ts, typ, bead, target)
	}
	body := strings.Join([]string{
		line("2026-10-27T09:00:00Z", "sling", "gt-a", "gastown/polecats/capable"),
		line("2026-10-27T09:30:00Z", "sling", "gt-a", "gastown/polecats/rictus"),
		line("2026-10-27T10:00:00Z", "done", "gt-a", "gastown/polecats/rictus"),
		line("2026-10-27T10:30:00Z", "sling", "gt-a", "gastown/polecats/nux"),
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(town, gtevents.EventsFile), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := gtevents.NewDispatchReader(town).Starts()
	if err != nil {
		t.Fatalf("dispatch reader: %v", err)
	}
	if want := time.Date(2026, 10, 27, 10, 30, 0, 0, time.UTC); !got["gt-a"].Equal(want) {
		t.Errorf("gt-a dispatch = %v, want the dispatch after its done event, %v", got["gt-a"], want)
	}
}

// The Age column shows the clock the overrun guard judges: a bead whose READY
// TO LAND block records a submission that ended its run is dated from the
// dispatch after it, so a rework re-slung after a landing rejection reads its
// own age and not the submitted run's (gt-chd44). A bead the log does not date
// gets the zero time, the agent bead no longer dating it (agent bead retirement).
func TestDashHookTimeDatesASubmittedBeadFromItsRework(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	line := func(ts, typ, bead string) string {
		return fmt.Sprintf(`{"ts":%q,"source":"gt","type":%q,"actor":"x","payload":{"bead":%q}}`, ts, typ, bead)
	}
	body := strings.Join([]string{
		line("2026-10-27T09:00:00Z", "sling", "gt-a"),
		line("2026-10-27T11:00:00Z", "sling", "gt-a"),
		line("2026-10-27T09:00:00Z", "sling", "gt-b"),
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(town, gtevents.EventsFile), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	dispatches := gtevents.NewDispatchReader(town)
	dispatched, err := dispatches.Starts()
	if err != nil {
		t.Fatalf("dispatch reader: %v", err)
	}
	ready := &beads.Issue{ID: "gt-a", Notes: "READY TO LAND\nBranch: polecat/capable/gt-a+x\nHead: " +
		strings.Repeat("a", 40) + "\nTarget: main\nWorker: capable\nSubmitted: 2026-10-27T10:00:00Z\n"}
	if got, want := dashHookTime(town, ready, dispatched, dispatches), time.Date(2026, 10, 27, 11, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("hook time = %v, want the dispatch after the submission, %v", got, want)
	}

	unsubmitted := &beads.Issue{ID: "gt-b"}
	if got, want := dashHookTime(town, unsubmitted, dispatched, dispatches), time.Date(2026, 10, 27, 9, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("hook time = %v, want the bead's first dispatch, %v", got, want)
	}

	undated := &beads.Issue{ID: "gt-undated"}
	if got := dashHookTime(town, undated, dispatched, dispatches); !got.IsZero() {
		t.Errorf("hook time = %v, want the zero time for a bead the log does not date", got)
	}
}

// The Age of a seat the overrun guard restarted reads the restart the guard
// saved for the run, the clock it stops the seat on, not the dispatch the run
// began with (gt-y9lkx). A run with no saved restart keeps its dispatch.
func TestDashHookTimeDatesARestartedSeatFromTheGuardsRestart(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	body := `{"ts":"2026-10-27T11:00:00Z","source":"gt","type":"sling","actor":"x","payload":{"bead":"gt-a"}}` + "\n"
	if err := os.WriteFile(filepath.Join(town, gtevents.EventsFile), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	dispatches := gtevents.NewDispatchReader(town)
	dispatched, err := dispatches.Starts()
	if err != nil {
		t.Fatalf("dispatch reader: %v", err)
	}
	bead := &beads.Issue{ID: "gt-a"}
	dispatch := time.Date(2026, 10, 27, 11, 0, 0, 0, time.UTC)
	restart := time.Date(2026, 10, 27, 13, 0, 0, 0, time.UTC)

	if got := dashHookTime(town, bead, dispatched, dispatches); !got.Equal(dispatch) {
		t.Fatalf("hook time = %v, want the dispatch %v before any restart is saved", got, dispatch)
	}

	// The guard's state file, as it saves an adopted restart of the run
	// dispatched at 11:00.
	stateDir := filepath.Join(town, ".runtime", "overrun-guard")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	state := fmt.Sprintf(`{"bead":"gt-a","restart_sling_at":%q,"restarted_at":%q,"restart_resets":1}`,
		dispatch.Format(time.RFC3339), restart.Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(stateDir, "gt-a.json"), []byte(state), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := dashHookTime(town, bead, dispatched, dispatches); !got.Equal(restart) {
		t.Errorf("hook time = %v, want the guard's restart %v", got, restart)
	}
}

func TestDashDispatchesReportAnUnreadableLog(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	// A directory where the log belongs: the read fails, and a town whose
	// dispatches cannot be read must not date every bead from now.
	if err := os.Mkdir(filepath.Join(town, gtevents.EventsFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := gtevents.NewDispatchReader(town).Starts(); err == nil {
		t.Fatal("the dispatch reader read an unreadable log as an empty one")
	}
}

// dashSeats fails closed on an unreadable dispatch record: the polecat panel
// reads as unavailable (the hub keeps its last good list) rather than dating
// every seat from a fallback the guard does not use (gt-tzbtf).
func TestDashSeatsReportsAnUnreadableDispatchRecord(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := os.MkdirAll(filepath.Join(town, "mayor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(town, "mayor", "rigs.json"), []byte(`{"version":1,"rigs":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(town, gtevents.EventsFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := dashSeats(town, nil, false, newDashSeatCache(), gtevents.NewDispatchReader(town), fakeSessionLister{}); err == nil {
		t.Fatal("dashSeats read an unreadable dispatch record as a town with no dispatches")
	}
}

// TestDashSeatsReadsSeatAgentFromIntentRecord is gt-5pl4gi (finding
// f74e687d7a56): the dashboard's seat list names a seat's agent from its intent
// record, re-read on every poll, so a model switch shows as soon as the new
// sling records it rather than when the classification cache expires. The test
// drives dashSeatsWith, the body dashSeats runs, with the rig's bead store
// answered by a stub; the second poll reuses the cached classification, so
// only the per-poll record read can name the new agent.
func TestDashSeatsReadsSeatAgentFromIntentRecord(t *testing.T) {
	t.Parallel()
	rigPath := routeRigTown(t, beads.BackendTracker)
	townRoot := filepath.Dir(rigPath)
	if err := os.MkdirAll(filepath.Join(rigPath, "polecats", "ember"), 0o755); err != nil {
		t.Fatalf("lay out the polecat: %v", err)
	}
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "rigs.json"), []byte(`{"version":1,"rigs":{"gastown":{}}}`), 0o644); err != nil {
		t.Fatalf("register the rig: %v", err)
	}
	cache := newDashSeatCache()
	seatAgent := func() string {
		// The unit tier starts no bd, so the rig's store is answered through
		// the same seam the production call fills with beads.New.
		openBeads := func(rigPath string) *beads.Beads {
			return beads.New(rigPath, beads.WithDirRunner((&seatCallLog{}).run))
		}
		seats, err := dashSeatsWith(townRoot, nil, true, cache, gtevents.NewDispatchReader(townRoot), fakeSessionLister{}, openBeads)
		if err != nil {
			t.Fatalf("dashSeats: %v", err)
		}
		for _, seat := range seats {
			if seat.Rig == "gastown" && seat.Name == "ember" {
				return seat.Item.Agent
			}
		}
		t.Fatalf("dashSeats reported no gastown/ember seat: %+v", seats)
		return ""
	}

	seat := polecatIntentSeat("gastown", "ember")
	if err := intent.MarkSlung(townRoot, seat, "sbx-haiku", "test", time.Now()); err != nil {
		t.Fatalf("record the sling: %v", err)
	}
	if got := seatAgent(); got != "sbx-haiku" {
		t.Fatalf("dashSeats names agent %q for ember, want the record's sbx-haiku", got)
	}

	if err := intent.MarkSlung(townRoot, seat, "claude-sonnet", "test", time.Now()); err != nil {
		t.Fatalf("record the model switch: %v", err)
	}
	if got := seatAgent(); got != "claude-sonnet" {
		t.Fatalf("dashSeats names agent %q for ember after the switch, want claude-sonnet from the record", got)
	}
}

// The seat's record of the hook is carried to the pane, which falls back to it
// when the feed holds no dispatch line for the bead (gt-jwmxo). A seat holding
// no work has no bead to date, so the time is not carried.
func TestBuildDashPolecatsCarriesTheSeatsHookTime(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 11, 18, 0, 0, 0, time.UTC)
	hooked := now.Add(-2 * time.Hour)
	got := buildDashPolecats(dashPolecatInputs{
		Now: now, SessionsKnown: true,
		Seats: []dashSeat{
			{Rig: "gastown", Name: "working", HookedAt: hooked,
				Item: dashItem(polecat.StateWorking, polecat.WorkstateDisposition{}), Issue: &beads.Issue{ID: "gt-1"}},
			{Rig: "gastown", Name: "idle", HookedAt: hooked,
				Item: dashItem(polecat.StateIdle, polecat.WorkstateDisposition{Reusable: true})},
		},
	})
	byName := map[string]dashboard.Polecat{}
	for _, p := range got {
		byName[p.Name] = p
	}
	if p := byName["working"]; p.Hooked == nil || !p.Hooked.Equal(hooked) {
		t.Errorf("working = %+v (want the seat's hook time)", p)
	}
	if p := byName["idle"]; p.Hooked != nil {
		t.Errorf("idle = %+v (a seat holding no work has no bead to date)", p)
	}
}

// A queued row is dated by its submit, not its hook: the bead's last write is
// the label write gt done makes, which is the same field the Landings panel
// ages the same bead's wait from, so the two readings cannot disagree
// (gt-iv7jf). Every other state leaves the clock to the hook time the hub
// fills.
func TestBuildDashPolecatsDatesAQueuedRowByItsSubmit(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 25, 18, 0, 0, 0, time.UTC)
	submitted := now.Add(-3 * time.Minute)
	issue := &beads.Issue{ID: "gt-1", Title: "one", UpdatedAt: submitted.Format(time.RFC3339)}
	got := buildDashPolecats(dashPolecatInputs{
		Now: now, SessionsKnown: true, Ready: map[string]bool{"gt-1": true, "gt-3": true},
		Seats: []dashSeat{
			{Rig: "gastown", Name: "queued", HookedAt: now.Add(-15 * time.Minute),
				Item: dashItem(polecat.StateWorking, polecat.WorkstateDisposition{}), Issue: issue},
			{Rig: "gastown", Name: "working",
				Item:  dashItem(polecat.StateWorking, polecat.WorkstateDisposition{}),
				Issue: &beads.Issue{ID: "gt-2", Title: "two", UpdatedAt: submitted.Format(time.RFC3339)}},
			{Rig: "gastown", Name: "undated", HookedAt: now.Add(-15 * time.Minute),
				Item: dashItem(polecat.StateWorking, polecat.WorkstateDisposition{}), Issue: &beads.Issue{ID: "gt-3", Title: "three"}},
		},
	})
	byName := map[string]dashboard.Polecat{}
	for _, p := range got {
		byName[p.Name] = p
	}
	if p := byName["queued"]; p.State != dashboard.StateQueued || p.StateSince == nil || !p.StateSince.Equal(submitted) {
		t.Errorf("queued = %+v (want its state since the submit, %s)", p, submitted)
	}
	if p := byName["working"]; p.StateSince != nil {
		t.Errorf("working = %+v (only the queued clock is not the hook time)", p)
	}
	if p := byName["undated"]; p.StateSince != nil {
		t.Errorf("undated = %+v (a bead with no last write leaves the hook time)", p)
	}
}

// A queued row whose last write does not parse has no submit clock the page can
// read, so it dates the wait from the hook. The row says so: the fallback must
// not pass for the submit time (gt-uqmdg).
func TestBuildDashPolecatsSaysWhenAQueuedRowsLastWriteDoesNotParse(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 25, 18, 0, 0, 0, time.UTC)
	got := buildDashPolecats(dashPolecatInputs{
		Now: now, SessionsKnown: true, Ready: map[string]bool{"gt-1": true},
		Seats: []dashSeat{{
			Rig: "gastown", Name: "queued", HookedAt: now.Add(-15 * time.Minute),
			Item:  dashItem(polecat.StateWorking, polecat.WorkstateDisposition{}),
			Issue: &beads.Issue{ID: "gt-1", Title: "one", UpdatedAt: "yesterday evening"},
		}},
	})
	if len(got) != 1 {
		t.Fatalf("got %d polecats, want 1", len(got))
	}
	p := got[0]
	if p.State != dashboard.StateQueued {
		t.Errorf("state = %q, want queued", p.State)
	}
	if p.StateSince != nil {
		t.Errorf("StateSince = %v, want nil: the last write does not parse", p.StateSince)
	}
	if !strings.Contains(p.Reason, "last write could not be read") {
		t.Errorf("reason = %q, want it to say the last write could not be read", p.Reason)
	}
}

func TestBuildDashPolecatsCarriesTheRigParkedFlag(t *testing.T) {
	t.Parallel()
	got := buildDashPolecats(dashPolecatInputs{
		Now: time.Now(), SessionsKnown: true,
		Seats: []dashSeat{
			{Rig: "beads", Name: "mutant", RigParked: true, Item: dashItem(polecat.StateIdle, polecat.WorkstateDisposition{})},
			{Rig: "gastown", Name: "agate", Item: dashItem(polecat.StateIdle, polecat.WorkstateDisposition{})},
		},
	})
	flags := map[string]bool{}
	for _, p := range got {
		flags[p.Name] = p.RigParked
	}
	if !flags["mutant"] || flags["agate"] {
		t.Errorf("rig parked flags = %v", flags)
	}
}

// Each polecat row carries the agent its own session was started with, so a
// session left over from before a model switch shows its own model beside one
// started after it (gt-lqa6p).
func TestBuildDashPolecatsCarriesEachPolecatsAgent(t *testing.T) {
	t.Parallel()
	cap1 := polecat.WorkstateDisposition{CountsTowardCapacity: true}
	old := dashItem(polecat.StateWorking, cap1)
	old.Agent = "deepseek-flash"
	fresh := dashItem(polecat.StateWorking, cap1)
	fresh.Agent = "claude-sonnet"
	pcs := buildDashPolecats(dashPolecatInputs{
		Now:           time.Now(),
		SessionsKnown: true,
		Seats: []dashSeat{
			{Rig: "gastown", Name: "leftover", Item: old, Issue: &beads.Issue{ID: "gt-1", Title: "one"}},
			{Rig: "gastown", Name: "newer", Item: fresh, Issue: &beads.Issue{ID: "gt-2", Title: "two"}},
		},
	})
	got := map[string]string{}
	for _, p := range pcs {
		got[p.Name] = p.Agent
	}
	if got["leftover"] != "deepseek-flash" || got["newer"] != "claude-sonnet" {
		t.Errorf("polecat agents = %v, want each session's own", got)
	}
}

// TestDashBeadSummary: a seat's hover text drops the dispatcher's attachment
// lines (a multi-line attached_args included) and shows the bead's Goal body,
// or the first paragraph when there is no Goal section (gt-dhc6o).
func TestDashBeadSummary(t *testing.T) {
	t.Parallel()
	block := beads.FormatAttachmentFields(&beads.AttachmentFields{
		AttachedMolecule: "gt-wisp-1",
		AttachedFormula:  "mol-polecat-work",
		AttachedAt:       "2026-10-16T03:33:52Z",
		AttachedArgs:     "HOST SAFETY\nno_merge: true\nnever rm",
		AttachedVars:     []string{"issue=gt-1"},
		DispatchedBy:     "daemon/spec-dispatch",
		FormulaVars:      "issue=gt-1",
	})
	tests := []struct {
		name, desc, want string
	}{
		{"goal body only", block + "\n\n## Goal\n\nShow the goal.\nSecond line.\n\n## Constraints\n\n- one\n", "Show the goal.\nSecond line."},
		{"goal last section", block + "\n\n## Constraints\n\n- one\n\n## Goal\n\nTail goal.\n", "Tail goal."},
		{"no goal: first paragraph", block + "\n\nFirst para\nstill first.\n\nSecond para.", "First para\nstill first."},
		{"only attachment lines", block, ""},
		{"empty", "  \n", ""},
		{"padded plain", "\n  short one \n", "short one"},
		{"goal heading any case and indent", "Intro.\n\n  ## goal  \n\nBody.\n", "Body."},
		{"empty goal section", "## Goal\n\n## Constraints\n\n- one\n", ""},
		{"goal keeps its ### subheadings", "## Goal\n\nTop.\n\n### Detail\n\nMore.\n\n## Gate\n\nx", "Top.\n\n### Detail\n\nMore."},
		{"first goal section wins", "## Goal\n\nOne.\n\n## Goal\n\nTwo.\n", "One."},
		{"goal heading with trailing text is not a goal", "## Goal: ship\n\nBody.\n\nOther.", "## Goal: ship"},
		{"single hash goal is not a goal", "# Goal\n\nBody.\n\nOther.", "# Goal"},
		{"CRLF line endings", "## Goal\r\n\r\nCrlf body.\r\n\r\n## Gate\r\n\r\nx\r\n", "Crlf body."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := dashBeadSummary(tt.desc); got != tt.want {
				t.Errorf("dashBeadSummary = %q, want %q", got, tt.want)
			}
		})
	}
}

// A pending seat-end record is not read: the daemon writes none now, so a
// finished seat with a stale record reads as the state its git facts give,
// never as kept (jev), in the table the dashboard draws (gt-1liriv).
func TestDashboardPolecatsIgnoresPendingSeatEndRecords(t *testing.T) {
	t.Parallel()
	town := dashSeatRigTown(t)
	record := filepath.Join(town, constants.DirRuntime, "sandbox-seat-ends", "gastown", "nux.json")
	if err := os.MkdirAll(filepath.Dir(record), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, []byte(`{"landing":{"BeadID":"gt-1","Submitted":"2026-11-10T09:08:00Z"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cache := newDashSeatCache()
	cache.seatRead = func(_, _, _ string, _ *beads.AgentFields) (*beads.AgentFields, error) {
		return &beads.AgentFields{CleanupStatus: "has_uncommitted"}, nil
	}
	cache.storeOpts = []beads.Option{beads.WithDirRunner(func(_ context.Context, _ string, args []string) ([]byte, []byte, error) {
		if slices.Contains(args, "wisp") && slices.Contains(args, "list") {
			return []byte(`{"wisps": [], "count": 0}`), nil, nil
		}
		return []byte("[]"), nil, nil
	})}
	var s dashboard.Summary
	dashboardPolecats(&s, town, nil, nil, true, nil, newDashLandings(town), cache, gtevents.NewDispatchReader(town), fakeSessionLister{})
	if len(s.Polecats) != 1 || s.Polecats[0].Name != "nux" {
		t.Fatalf("polecats = %+v, want the one nux seat", s.Polecats)
	}
	if p := s.Polecats[0]; p.State == dashboard.StateKept || p.StateSince != nil {
		t.Errorf("nux = state %q since %v, want no kept row and no state clock", p.State, p.StateSince)
	}
}

// A seats read that fails hides the table and names its reason on the summary:
// the first line of the error, with no path beyond the file name. The next read
// that succeeds carries no reason, so the page's note clears on that read
// (gt-6qc3nw.2).
func TestDashboardSeatsErrorNamesWhy(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	breaker := errors.New("dolt circuit breaker is open: server appears down, failing fast\n" +
		"  socket /sandbox/gt/.beads/dolt.sock")
	readers := func(err error) dashPolecatReaders {
		return dashPolecatReaders{
			seats: func(_ string, _ []string, _ bool, _ *dashSeatCache, _ *gtevents.DispatchReader, _ sessionLister) ([]dashSeat, error) {
				return nil, err
			},
		}
	}
	read := func(r dashPolecatReaders) dashboard.Summary {
		var s dashboard.Summary
		dashboardPolecatsWith(r, &s, town, nil, nil, true, nil, newDashLandings(town), newDashSeatCache(), gtevents.NewDispatchReader(town), fakeSessionLister{})
		return s
	}

	failed := read(readers(breaker))
	if !failed.SeatsError {
		t.Fatalf("a failed seats read did not set SeatsError")
	}
	const want = "dolt circuit breaker is open: server appears down, failing fast"
	if failed.SeatsWhy != want {
		t.Errorf("SeatsWhy = %q, want the error's first line %q", failed.SeatsWhy, want)
	}

	blank := read(readers(errors.New("\n  stack line")))
	if !blank.SeatsError || blank.SeatsWhy != dashWhyNoText {
		t.Errorf("a failed seats read with no error text: SeatsError=%v SeatsWhy=%q, want the error flagged and %q", blank.SeatsError, blank.SeatsWhy, dashWhyNoText)
	}

	ok := read(readers(nil))
	if ok.SeatsError || ok.SeatsWhy != "" {
		t.Errorf("a successful seats read kept SeatsError=%v SeatsWhy=%q, want both cleared", ok.SeatsError, ok.SeatsWhy)
	}
}
