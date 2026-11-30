package cmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
)

// seatShadowTown stages one sessionless polecat whose agent bead names hook as
// its hook, and returns the batch the dead-hooked walk reads it through with
// the window's lines captured, the town and the store.
func seatShadowTown(t *testing.T, name, hook string) (town string, db *beadsfake.Fake, batch *poolSeatBatch, lines *bytes.Buffer) {
	t.Helper()
	town = t.TempDir()
	writeTestRigsConfig(t, town, "gastown")
	writeTownPolecatDir(t, town, "gastown", name)
	db = beadsfake.New()
	seedPolecatAgentBead(db, town, "gastown", name, hook)
	lines = &bytes.Buffer{}
	batch = batchOverStore(town, db)
	batch.shadow = lines
	return town, db, batch, lines
}

// shadowLines is the batch's shadow output, one line per entry, and empty for
// a window that logged nothing.
func shadowLines(lines *bytes.Buffer) []string {
	out := strings.Split(strings.TrimSuffix(lines.String(), "\n"), "\n")
	if len(out) == 1 && out[0] == "" {
		return nil
	}
	return out
}

// TestAgentBeadRetireDeadHookedLogsTheHookDisagreement is P1.7's line: a seat
// whose intent record names one work bead and whose agent bead names another is
// logged once, in the form the overseer greps, when the dead-hooked walk reads
// the seat. Without the compare in the walk the buffer stays empty.
func TestAgentBeadRetireDeadHookedLogsTheHookDisagreement(t *testing.T) {
	t.Parallel()
	town, _, batch, lines := seatShadowTown(t, "ember", "gt-bead-hook")
	writeIntentRecord(t, intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}, town,
		intent.Record{WorkBead: "gt-intent-bead"})

	if _, _, err := rosterOverShadowBatch(&fakeLister{}, town, batch); err != nil {
		t.Fatalf("roster: %v", err)
	}
	want := []string{"agentbead_shadow: gastown/ember hook intent=gt-intent-bead bead=gt-bead-hook"}
	if got := shadowLines(lines); !reflect.DeepEqual(got, want) {
		t.Fatalf("shadow lines = %q, want %q", got, want)
	}
}

// TestAgentBeadRetireDeadHookedLogsOncePerSeat: the walk asks the seat's batch
// once, and a read that asks it again for the same seat neither logs a second
// line nor reads the seat's beads again — the window records a disagreeing
// seat, not each ask, and the batch's cache answers the second ask (gt-ac14z9,
// gt-hz9wkp).
func TestAgentBeadRetireDeadHookedLogsOncePerSeat(t *testing.T) {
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
	lines := &bytes.Buffer{}
	batch.shadow = lines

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
	if got := shadowLines(lines); len(got) != 1 {
		t.Fatalf("shadow lines = %q, want one line for the one seat", got)
	}
}

// TestAgentBeadRetireDeadHookedAgreeingSourcesLogNothing: a seat whose two
// sources name the same bead logs nothing, asked once or twice through
// disposition — the window's lines are the disagreements alone (gt-9h7c2n).
func TestAgentBeadRetireDeadHookedAgreeingSourcesLogNothing(t *testing.T) {
	t.Parallel()
	town, _, batch, lines := seatShadowTown(t, "ember", "gt-same")
	writeIntentRecord(t, intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}, town,
		intent.Record{WorkBead: "gt-same"})

	for range []int{0, 1} {
		if _, err := batch.disposition("gastown", "ember"); err != nil {
			t.Fatalf("disposition: %v", err)
		}
	}
	if got := shadowLines(lines); len(got) != 0 {
		t.Fatalf("shadow lines = %q, want none for a seat whose sources agree", got)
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
			town, db, batch, _ := seatShadowTown(t, "ember", tc.hook)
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
	town, _, batch, _ := seatShadowTown(t, "ember", "gt-hook")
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

// TestAgentBeadRetireDeadHookedStaysQuietWhereTheSourcesAgree: a seat whose two
// sources name the same bead, and a seat with neither, log nothing — the
// window's lines are the disagreements alone.
func TestAgentBeadRetireDeadHookedStaysQuietWhereTheSourcesAgree(t *testing.T) {
	t.Parallel()
	town, _, batch, lines := seatShadowTown(t, "ember", "gt-same")
	writeIntentRecord(t, intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}, town,
		intent.Record{WorkBead: "gt-same"})
	writeTownPolecatDir(t, town, "gastown", "flint")

	if _, _, err := rosterOverShadowBatch(&fakeLister{}, town, batch); err != nil {
		t.Fatalf("roster: %v", err)
	}
	if got := shadowLines(lines); len(got) != 0 {
		t.Fatalf("shadow lines = %q, want none", got)
	}
}

// TestAgentBeadRetireDeadHookedLogsAnUnreadableRecord: a record that exists and
// cannot be parsed is named as unreadable, not passed over as agreeing and not
// reported as a disagreement with a guessed value, and the count takes the
// error (gt-ejojbn): the seat stays counted and the error comes back beside it.
func TestAgentBeadRetireDeadHookedLogsAnUnreadableRecord(t *testing.T) {
	t.Parallel()
	town, db, batch, lines := seatShadowTown(t, "ember", "gt-work")
	db.Seed(beads.Issue{ID: "gt-work", Status: string(beads.StatusInProgress), Assignee: "gastown/polecats/ember"})
	seat := intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}
	if err := os.MkdirAll(filepath.Dir(seat.Path(town)), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(seat.Path(town), []byte("{not json"), 0o644); err != nil {
		t.Fatalf("write the corrupt record: %v", err)
	}

	seats, _, err := poolDeadHookedSessions(town, seatPool("deepseek-flash", 3), batch.disposition, nil, time.Unix(1760000000, 0))
	if err == nil {
		t.Fatal("poolDeadHookedSessions returned no error for an unreadable record")
	}
	got := shadowLines(lines)
	if len(got) != 1 || !strings.HasPrefix(got[0], "agentbead_shadow: gastown/ember record unreadable, hook not compared: ") {
		t.Fatalf("shadow lines = %q, want one unreadable-record line for gastown/ember", got)
	}
	counted := false
	for _, s := range seats {
		counted = counted || (s.rig == "gastown" && s.polecat == "ember" && s.deadHooked)
	}
	if !counted {
		t.Fatalf("an unreadable record changed the count: %+v", seats)
	}
}

// TestAgentBeadRetireDeadHookedNoRecordIsNotADisagreement: Read answers a
// missing record as zero facts, the facts a record naming no work bead also
// answers, and comparing them with a bead hook logs a disagreement no record
// states. The seat is not logged and still counts on its bead.
func TestAgentBeadRetireDeadHookedNoRecordIsNotADisagreement(t *testing.T) {
	t.Parallel()
	town, db, batch, lines := seatShadowTown(t, "ember", "gt-work")
	db.Seed(beads.Issue{ID: "gt-work", Status: string(beads.StatusInProgress), Assignee: "gastown/polecats/ember"})

	sessions, _, err := rosterOverShadowBatch(&fakeLister{}, town, batch)
	if err != nil {
		t.Fatalf("roster: %v", err)
	}
	if got := shadowLines(lines); len(got) != 0 {
		t.Fatalf("shadow lines = %q, want none for a seat with no intent record", got)
	}
	counted := false
	for _, s := range sessions {
		counted = counted || (s.rig == "gastown" && s.polecat == "ember" && s.deadHooked)
	}
	if !counted {
		t.Fatalf("a missing record changed the count: %+v", sessions)
	}
}

// TestAgentBeadRetireDeadHookedLogsAnEmptyWorkBead: a record that exists and
// names no work bead while its agent bead holds one is the disagreement the
// window exists to report, so the missing-record skip must not swallow it.
func TestAgentBeadRetireDeadHookedLogsAnEmptyWorkBead(t *testing.T) {
	t.Parallel()
	town, _, batch, lines := seatShadowTown(t, "ember", "gt-bead-hook")
	writeIntentRecord(t, intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}, town,
		intent.Record{Agent: "deepseek-flash"})

	if _, _, err := rosterOverShadowBatch(&fakeLister{}, town, batch); err != nil {
		t.Fatalf("roster: %v", err)
	}
	want := []string{"agentbead_shadow: gastown/ember hook intent= bead=gt-bead-hook"}
	if got := shadowLines(lines); !reflect.DeepEqual(got, want) {
		t.Fatalf("shadow lines = %q, want %q", got, want)
	}
}

// cacheSeatRead fills the batch's seat cache with the batch's own seat read,
// without the shadow line a disposition call would log, so a test can drive
// disposition's cached branch alone.
func cacheSeatRead(t *testing.T, town string, batch *poolSeatBatch, rigName, polecatName string) {
	t.Helper()
	seat, _, err := poolReadSeatBeads(town, rigName, polecatName, batch.seatReads(rigName))
	if err != nil {
		t.Fatalf("read the seat for the cache: %v", err)
	}
	rb := batch.rig(rigName)
	rb.seatMu.Lock()
	defer rb.seatMu.Unlock()
	if rb.seats == nil {
		rb.seats = make(map[string]poolSeatBeadRead)
	}
	rb.seats[polecatName] = seat
}

// TestPoolHookRetireShadowFromDisposition is P1.7's evidence surviving the hook
// read's retirement: with the hook read gone, disposition alone logs the one
// disagreement line with both values, from the read it makes and from the seat
// already in the batch's cache (gt-9h7c2n).
func TestPoolHookRetireShadowFromDisposition(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		cached bool
	}{
		{name: "the read it makes"},
		{name: "the seat already read", cached: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, _, batch, lines := seatShadowTown(t, "ember", "gt-bead-hook")
			writeIntentRecord(t, intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}, town,
				intent.Record{WorkBead: "gt-intent-bead"})
			if tc.cached {
				cacheSeatRead(t, town, batch, "gastown", "ember")
			}

			if _, err := batch.disposition("gastown", "ember"); err != nil {
				t.Fatalf("disposition: %v", err)
			}
			want := []string{"agentbead_shadow: gastown/ember hook intent=gt-intent-bead bead=gt-bead-hook"}
			if got := shadowLines(lines); !reflect.DeepEqual(got, want) {
				t.Fatalf("shadow lines = %q, want %q", got, want)
			}
		})
	}
}

// rosterOverShadowBatch is the seat picture the roster reads, over the batch
// whose shadow lines a test captures.
func rosterOverShadowBatch(lister sessionLister, town string, batch *poolSeatBatch) ([]poolSession, int, error) {
	return poolSeatSessionsProbedWith(lister, town, batch.disposition, nil, seatPool("deepseek-flash", 3))
}

// TestAgentBeadRetireHookBeadAsOverridesACopy: the wrapper answers the chosen
// work bead as the hook and leaves the parse it was handed alone, since the
// batch answers another seat from that parse.
func TestAgentBeadRetireHookBeadAsOverridesACopy(t *testing.T) {
	t.Parallel()
	original := &beads.AgentFields{HookBead: "gt-bead-hook", AgentState: "done"}
	read := hookBeadAs(func(beads.Client, string) (*beads.Issue, *beads.AgentFields, error) {
		return &beads.Issue{ID: "gt-agent"}, original, nil
	}, "gt-record")
	_, fields, err := read(nil, "gt-agent")
	if err != nil {
		t.Fatalf("hookBeadAs read: %v", err)
	}
	if fields.HookBead != "gt-record" {
		t.Errorf("hook = %q, want the chosen gt-record", fields.HookBead)
	}
	if original.HookBead != "gt-bead-hook" {
		t.Errorf("the shared parse's hook = %q, want it left at gt-bead-hook", original.HookBead)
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
