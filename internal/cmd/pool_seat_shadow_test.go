package cmd

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
)

// deadHookedSeatTown stages one sessionless polecat and returns the town, its
// store and the batch the dead-hooked walk reads it through.
func deadHookedSeatTown(t *testing.T, name, hook string) (town string, db *beadsfake.Fake, batch *poolSeatBatch) {
	t.Helper()
	town = t.TempDir()
	writeTestRigsConfig(t, town, "gastown")
	writeTownPolecatDir(t, town, "gastown", name)
	db = beadsfake.New()
	seedPolecatAgentBead(db, town, "gastown", name, hook)
	batch = batchOverStore(town, db)
	return town, db, batch
}

// TestAgentBeadRetireDeadHookedSecondAskReusesTheRead: a second ask answers
// from the batch's cached read instead of reading the beads again (gt-ac14z9).
func TestAgentBeadRetireDeadHookedSecondAskReusesTheRead(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeTestRigsConfig(t, town, "gastown")
	writeTownPolecatDir(t, town, "gastown", "ember")
	db := beadsfake.New()
	seedPolecatAgentBead(db, town, "gastown", "ember", "gt-bead-hook")
	writeIntentRecord(t, intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}, town,
		intent.Record{WorkBead: "gt-intent-bead"})

	// The batch's list reads are refused, so every ask for the seat falls back
	// to the per-seat reads the counting store sees: the second ask's store
	// calls are the cache's, and can only be none if disposition kept the first
	// ask's read.
	store := newCountingStore(db)
	store.failBatch = true
	batch := batchOver(town, store)

	if _, err := batch.disposition("gastown", "ember"); err != nil {
		t.Fatalf("disposition: %v", err)
	}
	first := seatReadCountsOf(store)
	if first.lists == 0 && len(first.multis) == 0 && len(first.shows) == 0 && first.assigned == 0 {
		t.Fatal("the first ask spent no store calls; the read comparison would be vacuous")
	}
	if _, err := batch.disposition("gastown", "ember"); err != nil {
		t.Fatalf("disposition again: %v", err)
	}
	if got := seatReadCountsOf(store); !reflect.DeepEqual(got, first) {
		t.Errorf("the second ask's reads = %+v, want the first read's %+v", got, first)
	}
}

// TestAgentBeadRetireDeadHookedCountReadsTheRecord is gt-ejojbn: the count takes
// a sessionless seat's work bead from its intent record (poolSeatWorkBead). An
// empty work_bead keeps the agent bead's hook (ruled 11-30), so a seat is freed
// only when that hook is empty too.
func TestAgentBeadRetireDeadHookedCountReadsTheRecord(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		hook   string // the agent bead's hook_bead
		bead   string // the in-progress bead in the store
		record intent.Record
		want   bool
	}{
		{
			name:   "a record naming non-terminal work counts the seat",
			record: intent.Record{WorkBead: "gt-intent"},
			bead:   "gt-intent",
			want:   true,
		},
		{
			name:   "a recorded turn state with no work bead keeps the bead's hook",
			hook:   "gt-hook",
			record: intent.Record{TurnState: "done"},
			bead:   "gt-hook",
			want:   true,
		},
		{
			name:   "a finished turn with no work bead and no bead hook frees the seat",
			record: intent.Record{TurnState: "done"},
			want:   false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, db, batch := deadHookedSeatTown(t, "ember", tc.hook)
			if tc.bead != "" {
				db.Seed(beads.Issue{ID: tc.bead, Status: string(beads.StatusInProgress)})
			}
			writeIntentRecord(t, intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}, town, tc.record)

			seats, _, err := poolDeadHookedSessions(town, seatPool("deepseek-flash", 3), batch.disposition, nil, time.Unix(1760000000, 0))
			if err != nil {
				t.Fatalf("poolDeadHookedSessions: %v", err)
			}
			counted := false
			for _, s := range seats {
				counted = counted || (s.rig == "gastown" && s.polecat == "ember" && s.deadHooked)
			}
			if counted != tc.want {
				t.Fatalf("dead-hooked seats = %+v, want the seat counted %v", seats, tc.want)
			}
		})
	}
}

// TestAgentBeadRetireDeadHookedRefusesAnUnshapedWorkBead: the record's work_bead
// comes from a file, so it must be shaped like a bead id before the count reads
// it as one. A value that is not is refused as an unreadable record: the seat
// stays counted and the error comes back beside it.
func TestAgentBeadRetireDeadHookedRefusesAnUnshapedWorkBead(t *testing.T) {
	t.Parallel()
	town, _, batch := deadHookedSeatTown(t, "ember", "gt-hook")
	writeIntentRecord(t, intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}, town,
		intent.Record{WorkBead: "gt/hook --force"})

	seats, _, err := poolDeadHookedSessions(town, seatPool("deepseek-flash", 3), batch.disposition, nil, time.Unix(1760000000, 0))
	if err == nil {
		t.Fatal("poolDeadHookedSessions returned no error for an unshaped work bead")
	}
	counted := false
	for _, s := range seats {
		counted = counted || (s.rig == "gastown" && s.polecat == "ember" && s.deadHooked)
	}
	if !counted {
		t.Fatalf("an unshaped work bead freed the seat: %+v", seats)
	}
}

// TestAgentBeadRetirePoolSeatFromRecord: the fields come from the record alone,
// and the agent bead the old seam read is never read.
func TestAgentBeadRetirePoolSeatFromRecord(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	db := beadsfake.New()
	seedPolecatAgentBead(db, town, "gastown", "ember", "gt-bead-work")
	store := newCountingStore(db)
	reads := poolSeatReadsForStores(slingStores{})
	reads.open = func(string) beads.Client { return store }
	writeIntentRecord(t, intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}, town,
		intent.Record{TurnState: "done", WorkBead: "gt-record-work"})
	seat, _, err := poolReadSeatBeads(town, "gastown", "ember", reads)
	if err != nil || seat.fields == nil || seat.fields.HookBead != "gt-record-work" {
		t.Fatalf("seat = %+v, err = %v, want the record's work and no error", seat, err)
	}
	if n := store.shows[beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(town, "gastown"), "gastown", "ember")]; n != 0 {
		t.Errorf("the seat read read the agent bead %d times, want none", n)
	}
}

// TestAgentBeadRetirePoolSeatSilentAndError: a silent record is a seat with no
// facts even when an agent bead answers, and a failing seat read is its error.
func TestAgentBeadRetirePoolSeatSilentAndError(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	db := beadsfake.New()
	seedPolecatAgentBead(db, town, "gastown", "ember", "gt-bead-work")
	reads := poolSeatReadsForStores(slingStores{})
	reads.open = func(string) beads.Client { return db }
	if seat, _, err := poolReadSeatBeads(town, "gastown", "ember", reads); err != nil || seat.fields != nil {
		t.Fatalf("a silent record read %+v, err = %v, want no facts and no error", seat, err)
	}
	reads.seatFields = func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) {
		return nil, errors.New("intent record unreadable")
	}
	if _, _, err := poolReadSeatBeads(town, "gastown", "ember", reads); err == nil || !strings.Contains(err.Error(), "intent record unreadable") {
		t.Fatalf("a failing seat read's error = %v, want it returned", err)
	}
}

// TestAgentBeadRetireLandingReadFailureKeepsTheProbedCount: a landing read that
// fails still answers with the count the dead-hooked walk probed (ruled 11-30).
// The seat is the town's only sessionless polecat, so the walk probed one.
func TestAgentBeadRetireLandingReadFailureKeepsTheProbedCount(t *testing.T) {
	t.Parallel()
	town, pool := deadHookedWalkTestTown(t, "ruby")
	writeLandingSeat(t, town, "gastown", "ruby", "gt-ruby")
	disposition := func(string, string) (poolSeatState, error) { return poolSeatState{}, nil }
	failWork := func([]string) (map[string]*beads.Issue, error) { return nil, errors.New("town read lost") }
	seats, probed, err := poolOccupiedSessionsProbed(&fakeLister{}, town, disposition, failWork, pool, func() time.Time { return time.Unix(1760000000, 0) }, nil)
	if err == nil || !strings.Contains(err.Error(), "reading landing seats' work beads") {
		t.Fatalf("poolOccupiedSessionsProbed = %v, want the failed landing read reported", err)
	}
	if seats != nil || probed != 1 {
		t.Fatalf("seats = %+v, probed = %d, want none and the walk's 1", seats, probed)
	}
}
