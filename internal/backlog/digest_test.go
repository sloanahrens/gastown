package backlog

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/testutil"
)

func TestMain(m *testing.M) {
	os.Exit(testutil.HermeticMain(m))
}

var clock = time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)

// issue is an open bead last updated ageDays before the clock; a negative age
// leaves the update time empty.
func issue(id, typ string, prio, ageDays int) *beads.Issue {
	b := &beads.Issue{ID: id, Title: "title " + id, Type: typ, Priority: prio, Assignee: "a-" + id}
	if ageDays >= 0 {
		b.UpdatedAt = clock.Add(-time.Duration(ageDays) * 24 * time.Hour).Format(time.RFC3339)
	}
	return b
}

func ids(es []Entry) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.ID)
	}
	return out
}

func TestBuildListsStaleOldestFirstAndCountsByPriority(t *testing.T) {
	t.Parallel()
	got := Build([]RigBeads{{Rig: "gastown", Beads: []*beads.Issue{
		issue("gt-new", "task", 1, 3),
		issue("gt-mid", "bug", 2, 15),
		issue("gt-edge", "task", 2, 14),
		issue("gt-old", "feature", 1, 40),
	}}, {Rig: "om"}}, clock, 14)

	if len(got.Rigs) != 2 || got.Rigs[1].Rig != "om" || got.Rigs[1].Count != 0 {
		t.Fatalf("rigs = %+v, want gastown and an empty om", got.Rigs)
	}
	r := got.Rigs[0]
	if want := []string{"gt-old", "gt-mid"}; !slices.Equal(ids(r.Beads), want) {
		t.Errorf("listed %q, want %q (the 14-day bead is not older than 14 days)", ids(r.Beads), want)
	}
	if r.Count != 2 || r.ByPriority[1] != 1 || r.ByPriority[2] != 1 {
		t.Errorf("count %d by priority %v, want 2 with one each at P1 and P2", r.Count, r.ByPriority)
	}
	if e := r.Beads[0]; e.AgeDays != 40 || e.Age() != "40d" || e.Priority != 1 || e.Assignee != "a-gt-old" || e.Title != "title gt-old" {
		t.Errorf("first entry = %+v, want age 40, P1, its assignee and title", e)
	}
}

func TestBuildSkipsNonWorkAndCrewSeatBeads(t *testing.T) {
	t.Parallel()
	got := Build([]RigBeads{{Rig: "gastown", Beads: []*beads.Issue{
		issue("gt-mol", "molecule", 2, 40),
		issue("gt-rig", "rig", 2, 40),
		issue("gt-crew-dunlin", "task", 2, 40),
		issue("gt-fix-crew-1", "task", 2, 20),
		issue("gt-none", "task", 3, -1),
	}}}, clock, 14)

	r := got.Rigs[0]
	if want := []string{"gt-none", "gt-fix-crew-1"}; !slices.Equal(ids(r.Beads), want) {
		t.Fatalf("listed %q, want %q: no update time is the oldest, a crew seat, a molecule and a rig are skipped", ids(r.Beads), want)
	}
	if e := r.Beads[0]; !e.Unknown || e.Age() != "unknown" {
		t.Errorf("entry with no update time = %+v, want Unknown and age \"unknown\"", e)
	}
}

func TestBuildSkipsAgentSeatBeads(t *testing.T) {
	t.Parallel()
	polecat := issue("gt-gastown-polecat-nux", "task", 2, 40)
	polecat.Labels = []string{"gt:agent"}
	crew := issue("gt-gastown-crew-dunlin", "task", 1, 40)
	crew.Labels = []string{"gt:agent"}
	got := Build([]RigBeads{{Rig: "gastown", Beads: []*beads.Issue{
		polecat,
		crew,
		issue("gt-fix-crew-1", "task", 3, 20),
	}}}, clock, 14)

	r := got.Rigs[0]
	if want := []string{"gt-fix-crew-1"}; !slices.Equal(ids(r.Beads), want) {
		t.Fatalf("listed %q, want %q: agent seat beads are skipped, a work bead whose id contains crew is listed", ids(r.Beads), want)
	}
	if r.Count != 1 || !maps.Equal(r.ByPriority, map[int]int{3: 1}) {
		t.Errorf("count %d by priority %v, want 1 with one at P3", r.Count, r.ByPriority)
	}
}

func TestBuildListsAtMost20PerRigCountingAll(t *testing.T) {
	t.Parallel()
	// 25 stale beads aged 15..39 days, priorities cycling 1, 2, 3.
	var many []*beads.Issue
	wantByPriority := map[int]int{}
	for i := 0; i < 25; i++ {
		p := 1 + i%3
		many = append(many, issue(fmt.Sprintf("gt-%02d", i), "task", p, 15+i))
		wantByPriority[p]++
	}
	// Exactly 20 stale beads: the cap keeps all of them.
	var exact []*beads.Issue
	for i := 0; i < 20; i++ {
		exact = append(exact, issue(fmt.Sprintf("gt-x%02d", i), "task", 2, 15+i))
	}
	got := Build([]RigBeads{
		{Rig: "over", Beads: many},
		{Rig: "exact", Beads: exact},
	}, clock, 14)

	over := got.Rigs[0]
	if len(over.Beads) != 20 {
		t.Fatalf("rig with 25 stale beads listed %d, want 20", len(over.Beads))
	}
	if over.Count != 25 {
		t.Errorf("count = %d, want 25: every stale bead counts, not only the listed ones", over.Count)
	}
	if !maps.Equal(over.ByPriority, wantByPriority) {
		t.Errorf("by priority = %v, want %v: all 25 counted", over.ByPriority, wantByPriority)
	}
	if first, last := over.Beads[0].ID, over.Beads[len(over.Beads)-1].ID; first != "gt-24" || last != "gt-05" {
		t.Errorf("listed %s through %s, want gt-24 through gt-05: the 20 oldest survive and the 5 newest are dropped", first, last)
	}

	if exact := got.Rigs[1]; len(exact.Beads) != 20 || exact.Count != 20 {
		t.Errorf("rig with exactly 20 stale beads listed %d and counted %d, want 20 and 20", len(exact.Beads), exact.Count)
	}
}

// TestIsWorkType: the digest reads task, bug and feature in any case with
// surrounding space, and no other type, the empty type included.
func TestIsWorkType(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		typ  string
		want bool
	}{
		{"task", true},
		{"bug", true},
		{"feature", true},
		{" Task ", true},
		{"BUG", true},
		{"rig", false},
		{"molecule", false},
		{"agent", false},
		{"epic", false},
		{"role", false},
		{"", false},
	} {
		if got := isWorkType(tc.typ); got != tc.want {
			t.Errorf("isWorkType(%q) = %v, want %v", tc.typ, got, tc.want)
		}
	}
}
