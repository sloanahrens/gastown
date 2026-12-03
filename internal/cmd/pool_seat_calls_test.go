package cmd

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/testutil/seatrecord"
)

// rosterCallsBefore is the number of bd reads the unfolded roster made over
// seatTown(t, 20) at d6851c36e: one ShowMultiple asking for the twenty agent
// beads and one List asking for the rig's assigned work. The agent-bead batch
// has since been deleted (gt-1ybt27), so the roster now pays only the List and
// is held to half the recorded baseline.
const rosterCallsBefore = 2

// countingCalls is the calls a countingStore was asked for: every read a bd
// subprocess would have been spent on.
func countingCalls(store *countingStore) int {
	total := len(store.multis) + store.lists + store.assigned
	for _, n := range store.shows {
		total += n
	}
	return total
}

// TestSpecRosterReadsTwentySeatsInHalfTheBaseline is gt-4efmk: the roster over
// the twenty-seat fixture costs at most half the bd calls it cost at
// d6851c36e, when the work list and the agent beads were two batches, and the
// seats it counts are the per-seat read's. The agent-bead batch is gone
// (gt-1ybt27), so over this fixture the roster's only batched read is the work
// list.
func TestSpecRosterReadsTwentySeatsInHalfTheBaseline(t *testing.T) {
	t.Parallel()
	town, db, lister := seatTown(t, 20)
	pool := seatPool("deepseek-flash", 30)

	perSeat := newCountingStore(db)
	want, err := poolSeatSessionsWith(lister, town, poolDispositionAnswering(town, seatReadsOver(perSeat)), nil, pool)
	if err != nil {
		t.Fatalf("per-seat roster: %v", err)
	}

	store := newCountingStore(db)
	reads := newSpecTickReads()
	snap, err := specRosterSnapshotWith(reads, town, pool, lister, func(string) beads.Client { return store }, time.Now)
	if err != nil {
		t.Fatalf("roster: %v", err)
	}
	assertSameSeats(t, snap.sessions, want)

	got := countingCalls(store)
	t.Logf("the roster spent %d bd calls over the twenty-seat fixture, at most half of the %d it spent at d6851c36e",
		got, rosterCallsBefore)
	if got*2 > rosterCallsBefore {
		t.Errorf("roster spent %d bd calls over the twenty-seat fixture, want at most half of the %d it spent at d6851c36e",
			got, rosterCallsBefore)
	}
	if reads.Calls() != got {
		t.Errorf("the tick's ledger counted %d calls, the store saw %d", reads.Calls(), got)
	}
}

// seatShape is one polecat of seatShapeTown: whether it has a live session, the
// hook and last source issue its seat record names, the status its agent bead
// is filed in ("-" for no bead at all, which leaves the seat's record silent),
// and one bead assigned to it.
type seatShape struct {
	name           string
	live           bool
	hook           string
	hookStatus     string
	hint           string
	agentStatus    string
	assigned       string
	assignedStatus string
}

// seatShapeTown is a rig of polecats in the shapes a roster has to tell apart.
// The seat's facts live in its intent record, the seat read's only source
// (gt-fqlkmr): the record is written done on s.hook with s.hint as its last
// source issue. The agent bead is seeded with the status the shape asks for and
// is not read. A hook or hint bead with an empty status is left absent, as a
// reference to a bead that no longer exists is.
func seatShapeTown(t *testing.T, shapes []seatShape) (string, *beadsfake.Fake, *fakeLister) {
	t.Helper()
	town := t.TempDir()
	writeTestRigsConfig(t, town, "gastown")
	db := beadsfake.New()
	lister := &fakeLister{sessions: map[string]map[string]string{}}
	prefix := beads.GetPrefixForRig(town, "gastown")
	for _, s := range shapes {
		writeTownPolecatDir(t, town, "gastown", s.name)
		if s.live {
			lister.sessions["gt-"+s.name] = map[string]string{"GT_ROLE": "gastown/polecats/" + s.name, "GT_AGENT": "deepseek-flash"}
		}
		if s.agentStatus != "-" {
			id := beads.PolecatBeadIDWithPrefix(prefix, "gastown", s.name)
			db.Seed(beads.Issue{ID: id, Title: id, Type: "task", Labels: []string{"gt:agent"}, Status: s.agentStatus})
			seatrecord.Write(t, town, "gastown", s.name, seatrecord.Fields{
				AgentState: "done", HookBead: s.hook, LastSourceIssue: s.hint,
			})
		}
		if s.hook != "" && s.hookStatus != "" {
			db.Seed(beads.Issue{ID: s.hook, Status: s.hookStatus})
		}
		if s.hint != "" {
			db.Seed(beads.Issue{ID: s.hint, Status: string(beads.StatusClosed)})
		}
		if s.assigned != "" {
			db.Seed(beads.Issue{ID: s.assigned, Status: s.assignedStatus, Assignee: "gastown/polecats/" + s.name})
		}
	}
	return town, db, lister
}

// TestSpecRosterSeatDispositionsAreUnchanged: the roster answers a seat's state
// the way the per-seat read does, whatever shape the seat is in. Each row puts a
// polecat in one state the decision turns on — a live session, a hooked bead, an
// assigned bead, a closed or absent hook, a closed source issue, an agent bead
// filed outside the work list, or no agent bead at all — and holds the batched
// read to the per-seat read's answer (gt-4efmk).
func TestSpecRosterSeatDispositionsAreUnchanged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		shapes []seatShape
	}{
		{"a live seat on a hooked bead", []seatShape{
			{name: "p01", live: true, hook: "gt-hooked", hookStatus: beads.StatusHooked},
		}},
		{"an idle seat with nothing live", []seatShape{
			{name: "p02"},
		}},
		{"a seat whose assigned bead is in progress", []seatShape{
			{name: "p03", assigned: "gt-prog", assignedStatus: string(beads.StatusInProgress)},
		}},
		{"a seat whose assigned bead is closed", []seatShape{
			{name: "p04", assigned: "gt-done", assignedStatus: string(beads.StatusClosed)},
		}},
		{"a seat whose hook bead is closed", []seatShape{
			{name: "p05", hook: "gt-closed-hook", hookStatus: string(beads.StatusClosed)},
		}},
		{"a seat whose hook bead is absent", []seatShape{
			{name: "p06", hook: "gt-absent"},
		}},
		{"a seat whose last source issue is closed", []seatShape{
			{name: "p07", hint: "gt-old-p07"},
		}},
		{"a seat whose agent bead is filed pinned", []seatShape{
			{name: "p08", agentStatus: string(beads.StatusPinned), assigned: "gt-prog-p08", assignedStatus: string(beads.StatusInProgress)},
		}},
		{"a seat with no agent bead", []seatShape{
			{name: "p09", agentStatus: "-"},
		}},
		{"a live seat whose agent bead is absent", []seatShape{
			{name: "p10", live: true, agentStatus: "-"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, db, _ := seatShapeTown(t, tc.shapes)
			names := make([]string, 0, len(tc.shapes))
			for _, s := range tc.shapes {
				names = append(names, s.name)
			}
			assertSameSeatVerdicts(t, town, db, names)
		})
	}
}

// TestSpecRosterFailsOnALandingReadItLoses is the failure branch of the
// landing read: a landing bead the batch does not hold is read by town, and a
// town read that fails fails the roster rather than reading the seat as free.
func TestSpecRosterFailsOnALandingReadItLoses(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeTestRigsConfig(t, town, "gastown")
	writeLandingSeat(t, town, "gastown", "ruby", "gt-ruby")
	db := beadsfake.New()
	seedPolecatAgentBead(t, db, town, "gastown", "ruby", "")
	db.Seed(beads.Issue{ID: "gt-ruby", Status: string(beads.StatusPinned), Labels: []string{land.LabelReadyToLand}})
	store := &showMultipleFails{countingStore: newCountingStore(db), fail: asksFor("gt-ruby")}

	_, err := specRosterSnapshotWith(newSpecTickReads(), town, seatPool("deepseek-flash", 30),
		&fakeLister{sessions: map[string]map[string]string{}}, func(string) beads.Client { return store }, time.Now)
	if err == nil || !strings.Contains(err.Error(), "reading landing seats' work beads") {
		t.Fatalf("roster = %v, want the failed landing read reported", err)
	}
}

// TestSpecRosterReadsALandingSeatFromTheBatch: a seat mid-landing is confirmed
// from the rig's batches. The work list the roster already read answers a bead
// it carries; for a bead it does not, one filed pinned, the rig's prefetch reads
// the bead its records name, the one batch the rig makes for it, so the
// town-wide read is spent on neither. The seat counts as held either way.
func TestSpecRosterReadsALandingSeatFromTheBatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status string
		town   int // the town-wide ShowMultiple calls the landing read costs
		rig    int // the rig's prefetch batches that name the landing bead
	}{
		{"a landing bead the work list carries", string(beads.StatusOpen), 0, 0},
		{"a landing bead the work list does not carry", string(beads.StatusPinned), 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeTestRigsConfig(t, town, "gastown")
			writeLandingSeat(t, town, "gastown", "ruby", "gt-ruby")
			db := beadsfake.New()
			seedPolecatAgentBead(t, db, town, "gastown", "ruby", "")
			db.Seed(beads.Issue{ID: "gt-ruby", Status: tc.status, Labels: []string{land.LabelReadyToLand}})
			pool := seatPool("deepseek-flash", 30)
			lister := &fakeLister{sessions: map[string]map[string]string{}}

			stores := map[string]*countingStore{}
			storeFor := func(dir string) beads.Client {
				if _, ok := stores[dir]; !ok {
					stores[dir] = newCountingStore(db)
				}
				return stores[dir]
			}
			snap, err := specRosterSnapshotWith(newSpecTickReads(), town, pool, lister, storeFor, time.Now)
			if err != nil {
				t.Fatalf("roster: %v", err)
			}
			held := 0
			for _, s := range snap.sessions {
				if s.name == "landing/gastown/ruby" && s.landing {
					held++
				}
			}
			if held != 1 {
				t.Fatalf("roster = %+v, want the landing seat held once", snap.sessions)
			}
			if townStore := stores[town]; len(townStore.multis) != tc.town {
				t.Errorf("town-wide batches = %v, want %d", townStore.multis, tc.town)
			}
			rigStore := stores[filepath.Join(town, "gastown")]
			if len(rigStore.multis) != tc.rig {
				t.Errorf("rig batches = %v, want %d", rigStore.multis, tc.rig)
			}
			for _, ids := range rigStore.multis {
				if strings.Join(ids, ",") != "gt-ruby" {
					t.Errorf("rig batch = %v, want the landing bead its records name", ids)
				}
			}
			if rigStore.lists != 1 {
				t.Errorf("rig work lists = %d, want one", rigStore.lists)
			}
		})
	}
}
