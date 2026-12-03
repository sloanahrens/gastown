package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/agentpause"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
)

// deadHookedSeatTown stages one sessionless polecat and returns the town, its
// store and the batch the dead-hooked walk reads it through. The agent bead is
// seeded alone; the test writes the intent record the seat read answers from
// (gt-fqlkmr).
func deadHookedSeatTown(t *testing.T, name, hook string) (town string, db *beadsfake.Fake, batch *poolSeatBatch) {
	t.Helper()
	town = t.TempDir()
	writeTestRigsConfig(t, town, "gastown")
	writeTownPolecatDir(t, town, "gastown", name)
	db = beadsfake.New()
	seedPolecatAgentBeadOnly(db, town, "gastown", name, hook)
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
	seedPolecatAgentBead(t, db, town, "gastown", "ember", "gt-bead-hook")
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
// a sessionless seat's work bead from its intent record (poolSeatWorkBead). The
// record is the seat read's only field source now (gt-fqlkmr), so an empty
// work_bead names no work and a clean finished turn frees the seat. It is also
// the silent-seat rule's test (gt-7ce4d8): the stopped silent row frees the
// seat, and each row after it is one fact the rule must still count.
func TestAgentBeadRetireDeadHookedCountReadsTheRecord(t *testing.T) {
	t.Parallel()
	now := time.Unix(1760000000, 0)
	seat := intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}
	cases := []struct {
		name   string
		bead   string                  // the in-progress bead in the store
		record intent.Record           // used when build is nil
		build  func(town string) error // the record write a town makes on the seat
		want   bool
	}{
		{
			name:   "a record naming non-terminal work counts the seat",
			record: intent.Record{WorkBead: "gt-intent", CleanupStatus: "clean"},
			bead:   "gt-intent",
			want:   true,
		},
		{
			name:   "a finished turn with no work bead frees the seat",
			record: intent.Record{TurnState: "done", CleanupStatus: "clean"},
			want:   false,
		},
		{
			name:  "a stopped silent record with no agent bead is freed",
			build: func(town string) error { return stopSeat(town, seat, "gt-hook", now) },
			want:  false,
		},
		{
			name:  "a silent record that is not stopped keeps the count",
			build: func(town string) error { return intent.SetCleanupStatus(town, seat, "clean", "gt done", now) },
			want:  true,
		},
		{
			name:  "a stopped record that is held keeps the count",
			build: func(town string) error { return afterStop(town, seat, now, func(r *intent.Record) { r.Frozen = true }) },
			want:  true,
		},
		// A record naming work or a turn answers the record's state rules, so
		// these two rows are counted by the full read and never reach the
		// silent-seat rule; they pin that neither shape is freed by it.
		{
			name: "a stopped record with a work bead keeps the count",
			bead: "gt-work",
			build: func(town string) error {
				return afterStop(town, seat, now, func(r *intent.Record) { r.WorkBead = "gt-work" })
			},
			want: true,
		},
		{
			name: "a stopped record with a turn state keeps the count",
			build: func(town string) error {
				return afterStop(town, seat, now, func(r *intent.Record) { r.TurnState = "stuck" })
			},
			want: true,
		},
		{
			name:  "a stopped record with a slung bead keeps the count",
			build: func(town string) error { return slungStoppedSeat(town, seat, "gt-slung", now) },
			want:  true,
		},
	}
	// Each row runs through the batch's read and through the sling's own seat
	// read, poolPolecatSeatStateWith, which the batch's cache never fills: the
	// silent-seat rule must answer both the same (gt-7ce4d8).
	for _, path := range []string{"batch", "direct"} {
		for _, tc := range cases {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				town, db, batch := deadHookedSeatTown(t, "ember", "")
				disposition := batch.disposition
				if path == "direct" {
					disposition = func(rig, name string) (poolSeatState, error) {
						return poolPolecatSeatStateWith(town, rig, name, batch.seatReads(rig))
					}
				}
				if tc.bead != "" {
					db.Seed(beads.Issue{ID: tc.bead, Status: string(beads.StatusInProgress)})
				}
				if tc.build != nil {
					if err := tc.build(town); err != nil {
						t.Fatalf("writing the seat's record: %v", err)
					}
				} else {
					writeIntentRecord(t, seat, town, tc.record)
				}

				seats, _, err := poolDeadHookedSessions(town, seatPool("deepseek-flash", 3), disposition, nil, now)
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
	for _, path := range []string{"batch", "direct"} {
		t.Run(path+"/a silent record that cannot be read keeps the seat", func(t *testing.T) {
			t.Parallel()
			town, _, batch := deadHookedSeatTown(t, "ember", "")
			if err := os.MkdirAll(filepath.Dir(seat.Path(town)), 0o755); err != nil {
				t.Fatalf("mkdir the record's directory: %v", err)
			}
			if err := os.WriteFile(seat.Path(town), []byte("{"), 0o644); err != nil {
				t.Fatalf("writing the broken record: %v", err)
			}
			disposition := batch.disposition
			if path == "direct" {
				disposition = func(rig, name string) (poolSeatState, error) {
					return poolPolecatSeatStateWith(town, rig, name, batch.seatReads(rig))
				}
			}
			seats, _, err := poolDeadHookedSessions(town, seatPool("deepseek-flash", 3), disposition, nil, now)
			if err == nil {
				t.Fatal("poolDeadHookedSessions returned no error for an unreadable record")
			}
			counted := false
			for _, s := range seats {
				counted = counted || (s.rig == "gastown" && s.polecat == "ember" && s.deadHooked)
			}
			if !counted {
				t.Fatalf("an unreadable record freed the seat: %+v", seats)
			}
		})
	}
}

// stopSeat applies the overrun stop's own writes to the seat (gt-7ce4d8).
func stopSeat(town string, seat intent.Seat, bead string, now time.Time) error {
	if err := intent.RecordClaim(town, seat, "deepseek-flash", bead, "gt sling", now); err != nil {
		return err
	}
	if err := agentpause.Retire(town, seat.Rig, seat.Role, seat.Name, "overrun_guard"); err != nil {
		return err
	}
	_, err := intent.ClearClaim(town, seat, bead, "overrun_guard", now)
	return err
}

// afterStop applies edit, one fact a stopped seat can still hold, to the record
// stopSeat leaves.
func afterStop(town string, seat intent.Seat, now time.Time, edit func(*intent.Record)) error {
	if err := stopSeat(town, seat, "gt-hook", now); err != nil {
		return err
	}
	_, err := intent.Update(town, seat, func(r *intent.Record) error { edit(r); return nil })
	return err
}

// slungStoppedSeat is a stopped record whose sling is still open and whose turn
// has ended: the claim was never cleared, and the recorded turn end is what
// leaves the seat silent to the record's state rules with the sling still set.
func slungStoppedSeat(town string, seat intent.Seat, bead string, now time.Time) error {
	if err := intent.RecordClaim(town, seat, "deepseek-flash", bead, "gt sling", now); err != nil {
		return err
	}
	ended := now.Add(time.Minute)
	if err := intent.IngestTurnEnd(town, seat, intent.TurnEnd{CleanupStatus: "clean"}, ended, "gt done", ended); err != nil {
		return err
	}
	return agentpause.Retire(town, seat.Rig, seat.Role, seat.Name, "overrun_guard")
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
	seedPolecatAgentBead(t, db, town, "gastown", "ember", "gt-bead-work")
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
	seedPolecatAgentBeadOnly(db, town, "gastown", "ember", "gt-bead-work")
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

// TestAgentBeadRetireBatchIgnoresTheAgentBead: the batch answers a seat's fields
// from its intent record alone, as the non-batch constructor does. A seeded
// agent bead naming a hook gives the seat no facts while the record is silent,
// and the record's work bead is the one the seat answers, so the agent bead is
// never the source (gt-fqlkmr).
func TestAgentBeadRetireBatchIgnoresTheAgentBead(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeTestRigsConfig(t, town, "gastown")
	writeTownPolecatDir(t, town, "gastown", "ember")
	db := beadsfake.New()
	seedPolecatAgentBeadOnly(db, town, "gastown", "ember", "gt-bead-work")
	batch := batchOverStore(town, db)

	seat, _, err := poolReadSeatBeads(town, "gastown", "ember", batch.seatReads("gastown"))
	if err != nil || seat.fields != nil {
		t.Fatalf("a silent record with a seeded agent bead read %+v, err = %v, want no facts and no error", seat, err)
	}
	writeIntentRecord(t, intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}, town,
		intent.Record{TurnState: "done", WorkBead: "gt-record-work", CleanupStatus: "clean"})
	seat, _, err = poolReadSeatBeads(town, "gastown", "ember", batch.seatReads("gastown"))
	if err != nil || seat.fields == nil || seat.fields.HookBead != "gt-record-work" {
		t.Fatalf("seat = %+v, err = %v, want the record's work bead and no error", seat, err)
	}
}

// TestAgentBeadRetireBatchRecordError: a batch whose seat record cannot be read
// returns that error rather than a seat with no facts, as the non-batch read
// does (gt-fqlkmr).
func TestAgentBeadRetireBatchRecordError(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeTestRigsConfig(t, town, "gastown")
	writeTownPolecatDir(t, town, "gastown", "ember")
	seat := intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}
	if err := os.MkdirAll(filepath.Dir(seat.Path(town)), 0o755); err != nil {
		t.Fatalf("mkdir the record's directory: %v", err)
	}
	if err := os.WriteFile(seat.Path(town), []byte("{"), 0o644); err != nil {
		t.Fatalf("writing the broken record: %v", err)
	}
	batch := batchOverStore(town, beadsfake.New())
	_, _, err := poolReadSeatBeads(town, "gastown", "ember", batch.seatReads("gastown"))
	if err == nil {
		t.Fatal("a batch over an unreadable record answered no error, want the record's error")
	}
	// The answer names the seat and the read that failed, so a seat read that
	// fails says whose record it could not answer and why (gt-fqlkmr).
	if !strings.Contains(err.Error(), "gastown/polecats/ember") || !strings.Contains(err.Error(), "malformed intent record") {
		t.Fatalf("batch record error = %q, want the seat name and the malformed-record error", err)
	}
}

// TestAgentBeadRetireSeatFieldsWithHookCopies: the wrapper the batch folds the
// record's chosen work bead through copies the fields it answers, so one seat's
// read never rewrites another's (gt-fqlkmr).
func TestAgentBeadRetireSeatFieldsWithHookCopies(t *testing.T) {
	t.Parallel()
	base := &beads.AgentFields{HookBead: "gt-base"}
	read := func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) { return base, nil }
	first, err := seatFieldsWithHook(read, "gt-first")("", "", "", nil)
	if err != nil || first.HookBead != "gt-first" {
		t.Fatalf("first read = %+v, err = %v, want the hook gt-first", first, err)
	}
	if base.HookBead != "gt-base" {
		t.Fatalf("the wrapped read mutated its fields to %q, want gt-base", base.HookBead)
	}
	second, err := seatFieldsWithHook(read, "gt-second")("", "", "", nil)
	if err != nil || second.HookBead != "gt-second" || first.HookBead != "gt-first" {
		t.Fatalf("second read = %+v (first %+v), err = %v, want gt-second with the first seat kept", second, first, err)
	}
}

// TestAgentBeadRetireSeatFieldsWithHookPassesTheRead: a wrapped read that fails
// makes the wrapper return that error and apply no hook, and a wrapped read that
// answers no fields and no error answers none (gt-fqlkmr).
func TestAgentBeadRetireSeatFieldsWithHookPassesTheRead(t *testing.T) {
	t.Parallel()
	readErr := errors.New("intent record unreadable")
	failed := func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) {
		return &beads.AgentFields{HookBead: "gt-base"}, readErr
	}
	if fields, err := seatFieldsWithHook(failed, "gt-hook")("", "", "", nil); err != readErr || fields == nil || fields.HookBead != "gt-base" {
		t.Fatalf("a failed read answered %+v, err = %v, want the read's fields unhooked and its error", fields, err)
	}
	silent := func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) { return nil, nil }
	if fields, err := seatFieldsWithHook(silent, "gt-hook")("", "", "", nil); err != nil || fields != nil {
		t.Fatalf("a silent read answered %+v, err = %v, want no fields and no error", fields, err)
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

// TestAgentBeadRetireDirectReadHoldsAnUnreadableRecord: the early return of the
// seat state reads the record itself when the read came from outside the batch
// (gt-7ce4d8), so a seam that answers no fields without reading the record
// still fails closed on a record that cannot be read.
func TestAgentBeadRetireDirectReadHoldsAnUnreadableRecord(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	seat := intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}
	if err := os.MkdirAll(filepath.Dir(seat.Path(town)), 0o755); err != nil {
		t.Fatalf("mkdir the record's directory: %v", err)
	}
	if err := os.WriteFile(seat.Path(town), []byte("{"), 0o644); err != nil {
		t.Fatalf("writing the broken record: %v", err)
	}
	reads := poolSeatReadsForStores(slingStores{})
	reads.open = func(string) beads.Client { return newCountingStore(beadsfake.New()) }
	reads.seatFields = func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) { return nil, nil }
	state, err := poolPolecatSeatStateWith(town, "gastown", "ember", reads)
	if err == nil {
		t.Fatalf("poolPolecatSeatStateWith returned no error for an unreadable record: %+v", state)
	}
}
