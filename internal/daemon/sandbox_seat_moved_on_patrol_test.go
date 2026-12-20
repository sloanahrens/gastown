package daemon

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/session"
)

// The branch the seat landed on and the other bead it was slung to afterwards.
const (
	movedOnLandedBead = "gt-hx8f5i"
	movedOnOtherBead  = "gt-lbyw8q"
	movedOnLanded     = "polecat/" + endPolecat + "/" + movedOnLandedBead + "+x1"
	movedOnOther      = "polecat/" + endPolecat + "/" + movedOnOtherBead + "+x1"
)

// movedOnRec is the kept record the branch guard writes for a seat whose work
// landed, with the agent bead's branch left to the row.
func movedOnRec() keptSandboxSeatRecord {
	return keptSandboxSeatRecord{
		Bead:    movedOnLandedBead,
		Reason:  seatWorksKeepPrefix + movedOnOther + ", not the landed " + movedOnLanded,
		Since:   time.Date(2026, 11, 12, 16, 57, 28, 0, time.UTC),
		Landing: &sandboxSeatLanding{BeadID: movedOnLandedBead, Branch: movedOnLanded, Landed: true},
	}
}

// A keep is the branch guard's for work that landed only. Every other record
// the pass may meet — an unlanded landing, a keep of another reason, and a
// record written before the landing facts were kept — is not one, and is left
// alone (gt-i72us8).
func TestMovedOnKeep(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		rec  func() keptSandboxSeatRecord
		want bool
	}{
		{name: "a landed keep", rec: movedOnRec, want: true},
		{name: "an unlanded landing", want: false, rec: func() keptSandboxSeatRecord {
			rec := movedOnRec()
			rec.Landing.Landed = false
			return rec
		}},
		{name: "a keep for another reason", want: false, rec: func() keptSandboxSeatRecord {
			rec := movedOnRec()
			rec.Reason = keptSeatReason
			return rec
		}},
		{name: "no landing facts", want: false, rec: func() keptSandboxSeatRecord {
			rec := movedOnRec()
			rec.Landing = nil
			return rec
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := movedOnKeep(tt.rec()); got != tt.want {
				t.Errorf("movedOnKeep = %v, want %v", got, tt.want)
			}
		})
	}
}

// movedOnSeat names the bead that landed exactly when the kept record is the
// branch guard's landed keep and the seat's agent bead works another bead: not
// for an absent or other record, a seat taken over onto the landed bead, a
// missing or branchless agent bead, and never for a record or agent bead that
// cannot be read. An unreadable agent bead is an error, not a keep, so a seat
// whose beacon cannot be read is never silently retained (gt-i72us8).
func TestMovedOnSeat(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// branch is the agent bead's branch; the default is another bead.
		branch string
		// noAgentBead leaves the seat's facts unrecorded.
		noAgentBead bool
		// badRecord writes an unreadable record instead of the landed keep.
		badRecord bool
		// absentRecord writes no record at all.
		absentRecord bool
		// notKeep seeds a record the branch guard did not write.
		notKeep bool
		// badSeatRecord leaves the seat's intent record unreadable.
		badSeatRecord bool
		wantMovedOn   bool
		wantLanded    string
		wantErr       string
	}{
		{name: "an absent record", absentRecord: true, branch: movedOnOther},
		{name: "another keep", notKeep: true, branch: movedOnOther},
		{name: "a seat on another bead", branch: movedOnOther, wantMovedOn: true, wantLanded: movedOnLandedBead},
		{name: "a seat on the landed bead", branch: movedOnLanded, wantLanded: movedOnLandedBead},
		{name: "a record that cannot be read", badRecord: true, branch: movedOnOther,
			wantErr: "cannot re-read its kept record"},
		{name: "an intent record that cannot be read", branch: movedOnOther,
			badSeatRecord: true, wantErr: "cannot read its intent record"},
		{name: "an absent seat record", noAgentBead: true, branch: movedOnOther, wantLanded: movedOnLandedBead},
		{name: "a sandbox record with an empty branch", branch: "", wantLanded: movedOnLandedBead},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := newKeptSeatPatrol(t, time.Date(2026, 11, 12, 16, 57, 28, 0, time.UTC))
			path, err := keptSandboxSeatPath(p.town, endRig, endPolecat)
			if err != nil {
				t.Fatal(err)
			}
			if !tt.absentRecord {
				rec := movedOnRec()
				if tt.notKeep {
					rec.Reason = keptSeatReason
				}
				if err := writeKeptSandboxSeat(p.town, endRig, endPolecat, rec); err != nil {
					t.Fatal(err)
				}
			}
			if tt.badRecord {
				if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if !tt.noAgentBead {
				p.seatFields.Branch = tt.branch
				seedMovedOnSeatBead(t, p.seatEndFake, endRig, endPolecat)
			}
			if tt.badSeatRecord {
				p.brokenRecord()
			}

			movedOn, landed, err := p.host.movedOnSeat(endRig, endPolecat, path)

			if movedOn != tt.wantMovedOn {
				t.Errorf("movedOnSeat movedOn = %v, want %v (landed %q, err %v)", movedOn, tt.wantMovedOn, landed, err)
			}
			if landed != tt.wantLanded {
				t.Errorf("movedOnSeat landed = %q, want %q", landed, tt.wantLanded)
			}
			switch {
			case tt.wantErr == "" && err != nil:
				t.Errorf("movedOnSeat error = %v, want nil", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Errorf("movedOnSeat error = %v, want one carrying %q", err, tt.wantErr)
			}
		})
	}
}

// movedOnPatrol seeds the fixture seat's kept record with the branch guard's
// reason and its agent bead with branch, and returns the patrol and the record
// path.
func movedOnPatrol(t *testing.T, branch string, landed bool) (*keptSeatPatrol, string) {
	t.Helper()
	p := newKeptSeatPatrol(t, time.Date(2026, 11, 12, 16, 57, 28, 0, time.UTC))
	p.seatFields.Branch = branch
	p.seedAgent()
	p.seedSandboxBranch()
	seedMovedOnRecord(t, p, seatWorksKeepPrefix+branch+", not the landed "+movedOnLanded, landed)
	path, err := keptSandboxSeatPath(p.town, endRig, endPolecat)
	if err != nil {
		t.Fatal(err)
	}
	return p, path
}

func seedMovedOnRecord(t *testing.T, p *keptSeatPatrol, reason string, landed bool) {
	t.Helper()
	rec := keptSandboxSeatRecord{
		Bead: movedOnLandedBead, Reason: reason, Since: p.clk.Now().Add(-time.Hour),
		Landing: &sandboxSeatLanding{BeadID: movedOnLandedBead, Branch: movedOnLanded, Landed: landed},
	}
	if err := writeKeptSandboxSeat(p.town, endRig, endPolecat, rec); err != nil {
		t.Fatal(err)
	}
}

// The pass drops a kept record whose seat has moved on to another bead, with
// the line naming the bead that landed. Every other answer keeps the record or
// leaves it for a later pass: a takeover onto the landed bead, a keep of
// another kind, an unlanded landing, a record or agent bead that cannot be
// read, a busy seat lock, a failed removal, and the same facts re-judged under
// the lock (gt-i72us8).
func TestPatrolScanDropsMovedOnKeptSeat(t *testing.T) {
	t.Parallel()
	dropLine := "patrol_scan: kept record of " + endRig + "/" + endPolecat +
		" dropped: the seat works another bead than the landed " + movedOnLandedBead
	tests := []struct {
		name string
		// branch is the agent bead's branch; "" is another bead than the landed.
		branch string
		// unlanded seeds the record with a landing that did not land.
		unlanded bool
		// passes is how many times the pass runs; 1 when zero.
		passes     int
		setup      func(t *testing.T, p *keptSeatPatrol)
		lock       func(t *testing.T, p *keptSeatPatrol, path string, fn func() error) error
		wantRecord bool
		wantLog    string
	}{
		{name: "moved on to another bead", wantRecord: false, wantLog: dropLine},
		{name: "taken over onto the landed bead", branch: movedOnLanded, wantRecord: true},
		{name: "a keep that is not the branch guard's", wantRecord: true,
			setup: func(t *testing.T, p *keptSeatPatrol) { seedMovedOnRecord(t, p, retiredRecordKeepReason, true) }},
		{name: "an unlanded landing", unlanded: true, wantRecord: true},
		{name: "an intent record that cannot be read", passes: 2, wantRecord: true,
			setup: func(t *testing.T, p *keptSeatPatrol) {
				path := endRecordSeat.Path(p.town)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantLog: "kept record of " + endRig + "/" + endPolecat + " kept: cannot read its intent record"},
		{name: "a removal that fails", wantRecord: true,
			setup: func(_ *testing.T, p *keptSeatPatrol) {
				p.host.removeKeptSeat = func(string, string, string) error { return errors.New("registry is read-only") }
			},
			wantLog: "kept: its record cannot be removed: registry is read-only"},
		{name: "a busy seat lock", wantRecord: true,
			lock: func(*testing.T, *keptSeatPatrol, string, func() error) error {
				return polecat.ErrSandboxSeatLockBusy
			},
			wantLog: "kept: polecat directory lock is busy"},
		{name: "a takeover under the lock", wantRecord: true,
			lock: func(t *testing.T, p *keptSeatPatrol, _ string, fn func() error) error {
				p.seatFields.Branch = movedOnLanded
				p.setAgent()
				return fn()
			}},
		{name: "a record that cannot be re-read under the lock", wantRecord: true,
			lock: func(_ *testing.T, _ *keptSeatPatrol, path string, fn func() error) error {
				if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
					return err
				}
				return fn()
			},
			wantLog: "kept: cannot re-read its kept record"},
		{name: "an intent record that cannot be read under the lock", wantRecord: true,
			lock: func(t *testing.T, p *keptSeatPatrol, _ string, fn func() error) error {
				path := endRecordSeat.Path(p.town)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					return err
				}
				if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
					return err
				}
				return fn()
			},
			wantLog: "kept: cannot read its intent record"},
		{name: "a kept-seat store that cannot be listed", wantRecord: false,
			setup: func(t *testing.T, p *keptSeatPatrol) {
				dir := keptSandboxSeatsDir(p.town)
				if err := os.RemoveAll(dir); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(dir, []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			wantLog: "the kept-seat records cannot be read, so none is dropped"},
		{name: "a record dropped under the lock first", wantRecord: false,
			lock: func(t *testing.T, p *keptSeatPatrol, _ string, fn func() error) error {
				if err := removeKeptSandboxSeat(p.town, endRig, endPolecat); err != nil {
					t.Fatal(err)
				}
				return fn()
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			branch := tt.branch
			if branch == "" {
				branch = movedOnOther
			}
			p, path := movedOnPatrol(t, branch, !tt.unlanded)
			if tt.setup != nil {
				tt.setup(t, p)
			}
			if tt.lock != nil {
				p.host.sandboxSeatLock = func(_, _ string, fn func() error) error { return tt.lock(t, p, path, fn) }
			}
			var logs strings.Builder
			p.host.d.logger = log.New(&logs, "", 0)
			for i := 0; i < max(tt.passes, 1); i++ {
				p.host.dropMovedOnKeptSeats()
			}

			if _, err := os.Stat(path); (err == nil) != tt.wantRecord {
				t.Errorf("record present = %v, want %v (stat: %v)", err == nil, tt.wantRecord, err)
			}
			if tt.wantLog == "" && strings.Contains(logs.String(), "patrol_scan: kept record of") {
				t.Errorf("the pass logged a line the row does not expect:\n%s", logs.String())
			}
			if tt.wantLog != "" {
				if got := strings.Count(logs.String(), tt.wantLog); got != 1 {
					t.Errorf("log carries %q %d times, want once:\n%s", tt.wantLog, got, logs.String())
				}
			}
		})
	}
}

// The pass archives a cleanup_status keep whose bead is closed and whose seat
// moved on or is gone, clearing the tally; a partial archive is finished. An
// orphan's intent record goes first. An open bead, a failed lookup or archive,
// and a takeover keep the record, logging a failure once (gt-gc08u3, gt-m4h07i).
func TestPatrolScanClosedBeadKeptSeat(t *testing.T) {
	t.Parallel()
	const keptLine = "patrol_scan: kept record of " + endRig + "/" + endPolecat + " kept: "
	const archivedLine = "patrol_scan: kept record of " + endRig + "/" + endPolecat + " archived: "
	const ev = "bead " + movedOnLandedBead + " is closed, kept since 2026-11-12T15:57:28Z"
	tests := []struct {
		name      string
		status    string
		noSeat    bool
		removes   int // removeSeatIntent calls over the two passes
		lookupErr error
		removeErr error
		intent    *[2]string
		setup     func(t *testing.T, p *keptSeatPatrol, path, archive string)
		lock      func(t *testing.T, p *keptSeatPatrol, path string, fn func() error) error
		archived  bool
		wantLog   string
	}{
		{name: "closed bead, seat on another bead", status: "closed", archived: true,
			wantLog: archivedLine + ev + ", the seat holds " + movedOnOtherBead + "; archived to "},
		{name: "closed bead, seat gone", status: "closed", noSeat: true, archived: true, removes: 1,
			wantLog: archivedLine + ev + ", the seat is gone; archived to "},
		{name: "open bead", status: "open"},
		{name: "partial archive finished", status: "closed", archived: true,
			setup: func(t *testing.T, _ *keptSeatPatrol, path, archive string) {
				if err := os.MkdirAll(filepath.Dir(archive), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(path, archive); err != nil {
					t.Fatal(err)
				}
			},
			wantLog: archivedLine + ev + ", the seat holds " + movedOnOtherBead + "; completed an interrupted archive at "},
		{name: "bead lookup fails", status: "closed", lookupErr: errors.New("bd show: store unavailable"), wantLog: keptLine},
		{name: "archive already there", status: "closed",
			setup:   func(t *testing.T, _ *keptSeatPatrol, _, archive string) { put(t, archive, "{}") },
			wantLog: keptLine + "its record cannot be archived: "},
		{name: "taken over under the lock", status: "closed",
			setup: func(t *testing.T, p *keptSeatPatrol, _, _ string) { seedPolecatDir(t, p.town, endRig, endPolecat) },
			lock: func(t *testing.T, p *keptSeatPatrol, _ string, fn func() error) error {
				p.seatFields.HookBead = movedOnLandedBead
				p.setAgent()
				return fn()
			},
			wantLog: keptLine + ev + ", but the seat still counts as there (hook \"" + movedOnLandedBead + "\", last source issue \"" + endBead + "\", sandbox record absent)"},
		{name: "record unreadable under the lock", status: "closed",
			lock: func(t *testing.T, _ *keptSeatPatrol, path string, fn func() error) error {
				if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
					t.Fatal(err)
				}
				return fn()
			},
			wantLog: keptLine + "decoding "},
		{name: "orphan seat, intent record removed", status: "closed", noSeat: true,
			intent: &[2]string{movedOnLandedBead, ""}, archived: true, removes: 1,
			wantLog: archivedLine + ev + ", the seat has no worktree and its record names no other bead; archived to "},
		{name: "intent removal fails", status: "closed", noSeat: true,
			intent: &[2]string{movedOnLandedBead, ""}, removeErr: errors.New("intent store is read-only"), removes: 2,
			wantLog: keptLine + "removing its intent record: intent store is read-only"},
		{name: "seat on another bead, intent record kept", status: "closed",
			intent: &[2]string{movedOnOtherBead, ""}, archived: true,
			wantLog: archivedLine + ev + ", the seat holds " + movedOnOtherBead + "; archived to "},
		{name: "seat with a worktree, intent record kept", status: "closed",
			intent: &[2]string{movedOnLandedBead, ""},
			setup:  func(t *testing.T, p *keptSeatPatrol, _, _ string) { seedPolecatDir(t, p.town, endRig, endPolecat) },
			wantLog: keptLine + ev + ", but the seat still counts as there (hook \"" + movedOnLandedBead +
				"\", last source issue \"" + endBead + "\", sandbox record absent)"},
		{name: "worktree check fails, intent record kept", status: "closed",
			setup: func(t *testing.T, p *keptSeatPatrol, _, _ string) {
				put(t, filepath.Join(p.town, endRig, "polecats"), "x")
			},
			wantLog: keptLine + "cannot check the seat's worktree: "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := newKeptSeatPatrol(t, time.Date(2026, 11, 12, 16, 57, 28, 0, time.UTC))
			seedMovedOnRecord(t, p, keptSeatReason, true)
			issues := map[string]*beads.Issue{movedOnLandedBead: {ID: movedOnLandedBead, Status: tt.status}}
			p.host.d.openWorkBeads = keptSeatHookReader{issues: issues, fail: map[string]error{movedOnLandedBead: tt.lookupErr}}.open
			p.seatFields.AgentState, p.seatFields.HookBead = string(beads.AgentStateWorking), movedOnOtherBead
			if !tt.noSeat {
				p.seedAgent()
			}
			if tt.intent != nil {
				seedIntentRecord(t, p.town, endRecordSeat, func(r *intent.Record) { r.WorkBead, r.SlungBead = tt.intent[0], tt.intent[1] })
			}
			// The record was kept since 15:57:28, so its archive is named for that stamp.
			archive := filepath.Join(constants.TownRuntimePath(p.town), "sandbox-seat-kept-archive", endRig, endPolecat+".20261112T155728Z.json")
			path, err := keptSandboxSeatPath(p.town, endRig, endPolecat)
			if err != nil {
				t.Fatal(err)
			}
			if tt.setup != nil {
				tt.setup(t, p, path, archive)
			}
			if tt.lock != nil {
				p.host.sandboxSeatLock = func(_, _ string, fn func() error) error { return tt.lock(t, p, path, fn) }
			}
			calls := 0
			p.host.removeSeatIntent = func(town string, s intent.Seat) error {
				calls++
				if tt.removeErr != nil {
					return tt.removeErr
				}
				return intent.Remove(town, s)
			}
			tally := gatewayTallyKey(endRig, endPolecat)
			p.host.d.gatewayTallies = map[string]gatewayTally{tally: {tries: 3}}
			var logs strings.Builder
			p.host.d.logger = log.New(&logs, "", 0)
			p.host.dropMovedOnKeptSeats()
			p.host.dropMovedOnKeptSeats()
			if calls != tt.removes {
				t.Errorf("removeSeatIntent called %d times over two passes, want %d", calls, tt.removes)
			}

			if got, want := keptRecordPresent(t, p.town, endRig, endPolecat), !tt.archived; got != want {
				t.Errorf("kept record present = %v, want %v", got, want)
			}
			// A fixture seat writes an intent record; a removed one is gone, and a failed removal leaves it.
			_, serr := os.Stat(endRecordSeat.Path(p.town))
			wantIntent := (!tt.noSeat || tt.intent != nil) && (tt.removeErr != nil || tt.removes == 0)
			if got := serr == nil; got != wantIntent || serr != nil && !errors.Is(serr, os.ErrNotExist) {
				t.Errorf("intent record present = %v, want %v (stat: %v)", got, wantIntent, serr)
			}
			if tt.archived {
				if rec, err := readKeptSandboxSeatRecord(archive); err != nil || rec.Bead != movedOnLandedBead {
					t.Errorf("the archive = %+v (%v), want the kept record of bead %s", rec, err, movedOnLandedBead)
				}
			} else if tt.removeErr != nil {
				if _, err := os.Stat(archive); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("archive exists after a failed intent removal (stat: %v), want none", err)
				}
			}
			if _, tallied := p.host.d.gatewayTallySnapshot()[tally]; tallied == tt.archived {
				t.Errorf("silent-gateway tally present = %v, want %v", tallied, !tt.archived)
			}
			out, want := logs.String(), tt.wantLog
			if tt.archived {
				want += archive
				if tt.removes > 0 && tt.removeErr == nil {
					want += "; removed its stale intent record"
				}
			}
			switch {
			case tt.wantLog == "" && strings.Contains(out, "patrol_scan: kept record of"):
				t.Errorf("the pass logged a kept-record line the row does not expect:\n%s", out)
			case tt.wantLog != "" && strings.Count(out, want) != 1:
				t.Errorf("log carries %q %d times, want once:\n%s", want, strings.Count(out, want), out)
			}
		})
	}
}

// A removal that fails after the seeded link names the removal and the archive,
// not the link's "file exists", and leaves both files (gt-7ibeyl).
func TestArchiveClosedBeadKeep(t *testing.T) {
	t.Parallel()
	p := newKeptSeatPatrol(t, time.Date(2026, 11, 12, 16, 57, 28, 0, time.UTC))
	since := time.Date(2026, 11, 12, 15, 57, 28, 0, time.UTC)
	src, err := keptSandboxSeatPath(p.town, endRig, endPolecat)
	if err != nil {
		t.Fatal(err)
	}
	dst := keptSandboxSeatArchivePath(p.town, endRig, endPolecat, since)
	put(t, src, "kept bytes")
	refused := func(string) error { return errors.New("removal refused") }
	if _, err := archiveKeptSandboxSeatWith(refused, p.town, endRig, endPolecat, since); err == nil {
		t.Fatal("the seeding archive returned no error")
	}
	_, _, err = p.host.archiveClosedBeadKeep(refused, endRig, endPolecat, src, keptSandboxSeatRecord{Since: since})
	if err == nil || !strings.Contains(err.Error(), "removing the kept record") || !strings.Contains(err.Error(), dst) || errors.Is(err, os.ErrExist) {
		t.Fatalf("error = %v, want one naming the removal and the archive %s, not the link's %v", err, dst, os.ErrExist)
	}
	for _, file := range []string{src, dst} {
		if data, err := os.ReadFile(file); err != nil || string(data) != "kept bytes" {
			t.Errorf("%s = %q (%v), want the kept bytes still there", file, data, err)
		}
	}
}

// The pass re-judges the seat under the lock: the first read judges the seat
// moved on to another bead, and a takeover onto the landed bead inside the
// sandboxSeatLock seam leaves the kept record KEPT (gt-t3cfp5).
func TestPatrolScanMovedOnRejudgedUnderLock(t *testing.T) {
	t.Parallel()
	p, path := movedOnPatrol(t, movedOnOther, true)
	locked := false
	p.host.sandboxSeatLock = func(_, _ string, fn func() error) error {
		locked = true
		p.seatFields.Branch = movedOnLanded
		p.setAgent()
		return fn()
	}
	var logs strings.Builder
	p.host.d.logger = log.New(&logs, "", 0)

	p.host.dropMovedOnKeptSeats()

	if !locked {
		t.Fatalf("the pass did not take the seat lock, so the first read did not judge the seat moved on:\n%s", logs.String())
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("the kept record is gone; the pass re-read the seat under the lock and kept a seat taken over onto the landed bead (stat: %v)", err)
	}
	if out := logs.String(); strings.Contains(out, "dropped") {
		t.Errorf("the pass logged a drop for a seat taken over onto the landed bead:\n%s", out)
	}
}

// movedOnWaitedPolecat is the second seat whose moved-on keep one budgeted tick
// does not reach. It sorts after the fixture seat, so that seat's record is
// always the one read first.
const movedOnWaitedPolecat = "beryl"

// seedMovedOnSeatBead writes seat rig/name's facts to its intent record and the
// branch to its sandbox record, and its agent bead, so the seat is a moved-on
// keep or a takeover. The seat end reads the intent record and the sandbox
// record; the agent bead stays for the readers that still take their facts from
// it.
func seedMovedOnSeatBead(t *testing.T, f *seatEndFake, rig, name string) {
	t.Helper()
	writeSeatRecordFor(t, f.town, rig, name, f.seatFields)
	if err := session.WriteSandboxRecord(f.town, session.SandboxRecord{
		Session: f.host.sessionName(rig, name), Rig: rig, Polecat: name,
		Gateway: "gw1", Branch: f.seatFields.Branch,
	}); err != nil {
		t.Fatal(err)
	}
	id := beads.AgentBeadIDFor(constants.RolePolecat, rig, name, f.town)
	if _, err := f.agentDB.Create(beads.CreateOptions{
		ID: id, Title: id, Labels: []string{"gt:agent"}, Priority: -1,
		Description: seatAgentDescription(id, f.seatFields),
	}); err != nil {
		t.Fatal(err)
	}
}

// keptRecordPresent reports whether seat rig/name still has a kept record.
func keptRecordPresent(t *testing.T, town, rig, name string) bool {
	t.Helper()
	path, err := keptSandboxSeatPath(town, rig, name)
	if err != nil {
		t.Fatal(err)
	}
	_, err = os.Stat(path)
	return err == nil
}

// One tick of the moved-on pass reads at most its budget of kept records: with
// a budget of 1 and two moved-on keeps it drops the first seat's record, leaves
// the second's for the next tick, and logs the stop with the budget it spent
// (gt-52noj3).
func TestPatrolScanMovedOnIsBounded(t *testing.T) {
	t.Parallel()
	p := newKeptSeatPatrol(t, time.Date(2026, 11, 12, 16, 57, 28, 0, time.UTC))
	for _, name := range []string{endPolecat, movedOnWaitedPolecat} {
		seedMovedOnSeatBead(t, p.seatEndFake, endRig, name)
		if err := writeKeptSandboxSeat(p.town, endRig, name, movedOnRec()); err != nil {
			t.Fatal(err)
		}
	}
	p.host.sandboxRecordBudget = 1
	var logs strings.Builder
	p.host.d.logger = log.New(&logs, "", 0)

	p.host.dropMovedOnKeptSeats()

	out := logs.String()
	dropped := strings.Count(out, "patrol_scan: kept record of "+endRig+"/")
	if dropped != 1 {
		t.Errorf("the tick dropped %d records, want its budget of 1:\n%s", dropped, out)
	}
	if keptRecordPresent(t, p.town, endRig, endPolecat) {
		t.Errorf("the fixture seat's record is still there; the tick read it and did not drop it:\n%s", out)
	}
	if !keptRecordPresent(t, p.town, endRig, movedOnWaitedPolecat) {
		t.Errorf("the second seat's record was read in the same tick; want it left for the next tick:\n%s", out)
	}
	want := "patrol_scan: moved-on kept-record pass stopped at its budget of 1 reads; the rest wait for the next tick"
	if got := strings.Count(out, want); got != 1 {
		t.Errorf("log carries the bound line %d times, want once:\n%s", got, out)
	}
}

// movedOnFarPolecat is the third seat, whose moved-on keep waits behind a
// record the pass reads and leaves.
const movedOnFarPolecat = "coral"

// movedOnSiblingRig is endRig extended by "-2". The record walk orders seats by
// rig, so endRig's seats come first; the joined key orders them the other way.
const movedOnSiblingRig = endRig + "-2"

// seedSeatOnBranch writes seat rig/name's agent bead on the landed bead's branch
// when takenOver, and on the branch of another bead otherwise: a seat taken
// over onto the landed bead keeps its record.
func seedSeatOnBranch(t *testing.T, f *seatEndFake, rig, name string, takenOver bool) {
	t.Helper()
	f.seatFields.Branch = movedOnOther
	if takenOver {
		f.seatFields.Branch = movedOnLanded
	}
	seedMovedOnSeatBead(t, f, rig, name)
}

// The pass continues where the last tick stopped. With a budget of 1 and two
// moved-on keeps, tick one drops the first and the next tick drops the second;
// and a record the pass reads and leaves (a seat taken over onto the landed
// bead) is not read again on every tick, so the moved-on record behind it is
// still reached (gt-qo9sb5).
func TestPatrolScanMovedOnRotates(t *testing.T) {
	t.Parallel()
	t.Run("two moved-on keeps", func(t *testing.T) {
		t.Parallel()
		p := newKeptSeatPatrol(t, time.Date(2026, 11, 12, 16, 57, 28, 0, time.UTC))
		for _, name := range []string{endPolecat, movedOnWaitedPolecat} {
			seedSeatOnBranch(t, p.seatEndFake, endRig, name, false)
			if err := writeKeptSandboxSeat(p.town, endRig, name, movedOnRec()); err != nil {
				t.Fatal(err)
			}
		}
		p.host.sandboxRecordBudget = 1

		p.host.dropMovedOnKeptSeats()
		if keptRecordPresent(t, p.town, endRig, endPolecat) {
			t.Errorf("the first tick did not drop the first moved-on record")
		}
		if !keptRecordPresent(t, p.town, endRig, movedOnWaitedPolecat) {
			t.Errorf("the first tick reached the second moved-on record; want it left for the next tick")
		}

		p.host.dropMovedOnKeptSeats()
		if keptRecordPresent(t, p.town, endRig, movedOnWaitedPolecat) {
			t.Errorf("the next tick did not drop the second moved-on record")
		}
	})
	t.Run("a rig name that prefixes another", func(t *testing.T) {
		t.Parallel()
		// endRig sorts before movedOnSiblingRig, but the joined key
		// "gastown-2/coral" sorts before "gastown/agate" ('-' is below '/'). The
		// cursor after agate must still reach coral.
		if !(endRig < movedOnSiblingRig) {
			t.Fatalf("rig %q does not sort before %q: the subtest's order is wrong", endRig, movedOnSiblingRig)
		}
		p := newKeptSeatPatrol(t, time.Date(2026, 11, 12, 16, 57, 28, 0, time.UTC))
		seedSeatOnBranch(t, p.seatEndFake, endRig, endPolecat, true)
		if err := writeKeptSandboxSeat(p.town, endRig, endPolecat, movedOnRec()); err != nil {
			t.Fatal(err)
		}
		seedSeatOnBranch(t, p.seatEndFake, movedOnSiblingRig, movedOnFarPolecat, false)
		if err := writeKeptSandboxSeat(p.town, movedOnSiblingRig, movedOnFarPolecat, movedOnRec()); err != nil {
			t.Fatal(err)
		}
		p.host.sandboxRecordBudget = 1

		p.host.dropMovedOnKeptSeats() // agate: taken over onto the landed bead, kept
		if !keptRecordPresent(t, p.town, endRig, endPolecat) {
			t.Fatal("the takeover's record was dropped; want it kept")
		}
		p.host.dropMovedOnKeptSeats() // the next tick reads past agate to coral
		if keptRecordPresent(t, p.town, movedOnSiblingRig, movedOnFarPolecat) {
			t.Errorf("the tick after the kept record did not reach the moved-on record in the rig that prefixes its own")
		}
	})
	t.Run("a kept record does not starve the next", func(t *testing.T) {
		t.Parallel()
		// The walk reads the seats in rig and name order; the subtest's story
		// needs them in the order agate, beryl, coral.
		if !(endPolecat < movedOnWaitedPolecat && movedOnWaitedPolecat < movedOnFarPolecat) {
			t.Fatalf("fixture names %q, %q, %q do not sort in the order the subtest reads them", endPolecat, movedOnWaitedPolecat, movedOnFarPolecat)
		}
		p := newKeptSeatPatrol(t, time.Date(2026, 11, 12, 16, 57, 28, 0, time.UTC))
		for _, seat := range []struct {
			name      string
			takenOver bool
		}{
			{name: endPolecat},
			{name: movedOnWaitedPolecat, takenOver: true},
			{name: movedOnFarPolecat},
		} {
			seedSeatOnBranch(t, p.seatEndFake, endRig, seat.name, seat.takenOver)
			if err := writeKeptSandboxSeat(p.town, endRig, seat.name, movedOnRec()); err != nil {
				t.Fatal(err)
			}
		}
		p.host.sandboxRecordBudget = 1

		p.host.dropMovedOnKeptSeats() // agate: moved on, dropped
		p.host.dropMovedOnKeptSeats() // beryl: taken over, kept
		if !keptRecordPresent(t, p.town, endRig, movedOnWaitedPolecat) {
			t.Errorf("the takeover's record was dropped; want it kept")
		}
		p.host.dropMovedOnKeptSeats() // coral: the record behind beryl
		if keptRecordPresent(t, p.town, endRig, movedOnFarPolecat) {
			t.Errorf("the tick after the kept record did not reach the moved-on record behind it")
		}
	})
}

// seedGatewayKeep writes the gateway-silent keep the seat's end records for a
// landed seat, with the landing's proof left to the row.
func seedGatewayKeep(t *testing.T, p *keptSeatPatrol, landed bool) {
	t.Helper()
	landing := sandboxSeatLanding{BeadID: movedOnLandedBead, Branch: movedOnLanded, Landed: landed}
	rec := keptSandboxSeatRecord{
		Bead: movedOnLandedBead, Reason: gatewayNoAnswerKeepReason(p.clk.Now()),
		Since: p.clk.Now().Add(-time.Hour), Tries: 3, Landing: &landing,
	}
	if err := writeKeptSandboxSeat(p.town, endRig, endPolecat, rec); err != nil {
		t.Fatal(err)
	}
}

// The pass drops a landed gateway-silent keep whose seat has moved on to
// another bead, and clears the seat's silent-gateway tally with it, so the
// tally cannot raise an item for a released seat (gt-29kb5p).
func TestMovedOnGatewaySilentKeepIsDropped(t *testing.T) {
	t.Parallel()
	p := newKeptSeatPatrol(t, time.Date(2026, 11, 12, 16, 57, 28, 0, time.UTC))
	p.seatFields.Branch = movedOnOther
	p.seedAgent()
	p.seedSandboxBranch()
	seedGatewayKeep(t, p, true)
	tallyKey := gatewayTallyKey(endRig, endPolecat)
	p.host.d.gatewayTallies = map[string]gatewayTally{tallyKey: {tries: 3}}

	p.host.dropMovedOnKeptSeats()

	if keptRecordPresent(t, p.town, endRig, endPolecat) {
		t.Errorf("the gateway-silent keep of a seat that moved on survived the pass")
	}
	if _, ok := p.host.d.gatewayTallySnapshot()[tallyKey]; ok {
		t.Errorf("the seat's silent-gateway tally survived the drop; a released seat must raise no item")
	}
}

// The same gateway-silent keep is kept when the seat still works the landed
// bead, when the landing is not Landed, and when the intent record cannot be
// read; a kept record's tally is left as it was (gt-29kb5p).
func TestMovedOnGatewaySilentKeepStays(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// branch is the agent bead's branch.
		branch string
		// landed is whether the record's landing proves the work landed.
		landed bool
		// badSeatRecord leaves the seat's intent record unreadable.
		badSeatRecord bool
		wantLog       string
	}{
		{name: "the seat still on the landed bead", branch: movedOnLanded, landed: true},
		{name: "the landing is not Landed", branch: movedOnOther, landed: false},
		{name: "the intent record cannot be read", branch: movedOnOther, landed: true,
			badSeatRecord: true,
			wantLog:       "kept record of " + endRig + "/" + endPolecat + " kept: cannot read its intent record"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := newKeptSeatPatrol(t, time.Date(2026, 11, 12, 16, 57, 28, 0, time.UTC))
			p.seatFields.Branch = tt.branch
			seedMovedOnSeatBead(t, p.seatEndFake, endRig, endPolecat)
			if tt.badSeatRecord {
				p.brokenRecord()
			}
			seedGatewayKeep(t, p, tt.landed)
			tallyKey := gatewayTallyKey(endRig, endPolecat)
			p.host.d.gatewayTallies = map[string]gatewayTally{tallyKey: {tries: 3}}
			var logs strings.Builder
			p.host.d.logger = log.New(&logs, "", 0)

			p.host.dropMovedOnKeptSeats()

			if !keptRecordPresent(t, p.town, endRig, endPolecat) {
				t.Errorf("the gateway-silent keep was dropped; want it kept")
			}
			if _, ok := p.host.d.gatewayTallySnapshot()[tallyKey]; !ok {
				t.Errorf("the seat's silent-gateway tally was cleared with a kept record")
			}
			if tt.wantLog != "" && !strings.Contains(logs.String(), tt.wantLog) {
				t.Errorf("log lacks %q:\n%s", tt.wantLog, logs.String())
			}
		})
	}
}

// One patrol_scan tick drops the kept record of a seat that has moved on to
// another bead: runPatrolScanOn calls the moved-on pass after the sandbox
// record walk, so the record is gone once the tick returns (gt-i72us8).
func TestPatrolScanTickDropsMovedOnKeptSeat(t *testing.T) {
	t.Parallel()
	p, path := movedOnPatrol(t, movedOnOther, true)
	d := p.host.d
	d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		PatrolScan: &PatrolScanConfig{Enabled: true},
	}}
	d.rogueBDRun.record(d.clk().Now())
	p.host.gateCheck = func(string, string) (string, error) { return "", nil }

	d.runPatrolScanOn(p.host)

	if _, err := os.Stat(path); err == nil {
		t.Errorf("the kept record of the moved-on seat survived one patrol_scan tick; want the tick to drop it")
	}
}
