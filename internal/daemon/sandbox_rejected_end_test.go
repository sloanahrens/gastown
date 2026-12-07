package daemon

import (
	"errors"
	"io"
	"log"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/session"
)

// The end a rejection runs deletes the rejected branch's held sandbox: the
// outbox is copied out first, then the record deleter removes it, and the end
// answers "" (gt-5fld0g).
func TestRejectedBranchEndDeletesTheSeatsSandbox(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent() // its agent bead hooks nothing
	sessionName := f.host.sessionName(endRig, endPolecat)
	rec := session.SandboxRecord{Session: sessionName, Rig: endRig, Polecat: endPolecat, Gateway: "gw1", Branch: endBranch}
	f.host.sandboxEndedMarker = func(string, string) (bool, error) { return true, nil }
	var steps []string
	f.host.sandboxOutboxCopy = func(string, session.SandboxRecord) error { steps = append(steps, "copy"); return nil }
	f.host.sandboxDeleter = func(string, session.SandboxRecord) error { steps = append(steps, "delete"); return nil }

	if why := f.host.rejectedBranchEnd(endBranch, "")("test", sessionName, rec); why != "" {
		t.Fatalf("the rejected branch's end answered %q, want the sandbox deleted", why)
	}
	if len(steps) != 2 || steps[0] != "copy" || steps[1] != "delete" {
		t.Fatalf("end steps = %q, want the outbox copied and then the sandbox deleted", steps)
	}
}

// A rejected seat still hooked to the rejected bead is not kept by the hook
// rule: the outbox is copied and the sandbox deleted (gt-8vko7e).
func TestRejectedEndDropsASeatThatHooksTheRejectedBead(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seatFields.AgentState = "working"
	f.seatFields.HookBead = endBead
	f.seedAgent()
	sessionName := f.host.sessionName(endRig, endPolecat)
	rec := session.SandboxRecord{Session: sessionName, Rig: endRig, Polecat: endPolecat, Gateway: "gw1", Branch: endBranch}
	f.host.sandboxEndedMarker = func(string, string) (bool, error) { return true, nil }
	var steps []string
	f.host.sandboxOutboxCopy = func(string, session.SandboxRecord) error { steps = append(steps, "copy"); return nil }
	f.host.sandboxDeleter = func(string, session.SandboxRecord) error { steps = append(steps, "delete"); return nil }

	if why := f.host.rejectedBranchEnd(endBranch, endBead)("test", sessionName, rec); why != "" {
		t.Fatalf("the rejected end answered %q, want the hooked seat freed", why)
	}
	if len(steps) != 2 || steps[0] != "copy" || steps[1] != "delete" {
		t.Fatalf("end steps = %q, want the outbox copied and then the sandbox deleted", steps)
	}
}

// The rejection's end keeps a seat hooked to another bead and one whose intent record cannot be read, answering each row's reason and deleting nothing (gt-hcccy1).
func TestRejectedEndKeepsOtherHooks(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		broken bool
		want   string
	}{
		{"a hook naming another bead", false, "hook_bead=gt-other1 is still set"},
		{"an unreadable record", true, "cannot read its intent record: reading seat facts for"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			f.seatFields.AgentState, f.seatFields.HookBead = "working", "gt-other1"
			f.seedAgent()
			if tt.broken {
				f.brokenRecord()
			}
			var logs strings.Builder
			f.host.d.logger = log.New(&logs, "", 0)
			rec := session.SandboxRecord{Session: f.host.sessionName(endRig, endPolecat), Rig: endRig, Polecat: endPolecat, Gateway: "gw1", Branch: endBranch}
			f.host.sandboxEndedMarker = func(string, string) (bool, error) { return true, nil }
			copied := 0
			f.host.sandboxOutboxCopy = func(string, session.SandboxRecord) error { copied++; return nil }
			why := f.host.rejectedBranchEnd(endBranch, endBead)("test", rec.Session, rec)
			if !strings.Contains(why, tt.want) {
				t.Errorf("the end answered %q, want it carrying %q", why, tt.want)
			}
			if len(f.deleted) != 0 || copied != 0 {
				t.Errorf("the end acted on a kept seat: copied %d outboxes, deleted %d sandboxes", copied, len(f.deleted))
			}
			if strings.Contains(logs.String(), "its ended seat's outbox is not applied") {
				t.Errorf("the end logged an outbox refusal for a seat it keeps:\n%s", logs.String())
			}
		})
	}
}

// The end a rejection runs keeps a sandbox whose record does not name the
// rejected branch, and one whose ended marker is not set: each refusal answers a
// reason of its own, and neither the copy nor the deleter runs (gt-5fld0g).
func TestRejectedBranchEndKeepsTheSandbox(t *testing.T) {
	t.Parallel()
	const (
		otherBranch   = "polecat/agate/gt-other+x1"
		notTheBranch  = "the sandbox record does not name the rejected branch"
		noBranchNamed = "<missing>"
	)
	// name, the rejected branch, the record's branch, whether the marker is
	// set, and the reason only that row produces.
	tests := []struct {
		name      string
		branch    string
		recBranch string
		markerSet bool
		want      string
	}{
		{"a record naming another branch", endBranch, otherBranch, true, "branch=" + otherBranch + " rejected_branch=" + endBranch + ": " + notTheBranch},
		{"an empty record branch with an empty argument", "", "", true, "branch=" + noBranchNamed + " rejected_branch=" + noBranchNamed + ": " + notTheBranch},
		{"an empty argument", "", endBranch, true, "branch=" + endBranch + " rejected_branch=" + noBranchNamed + ": " + notTheBranch},
		{"a marker not set", endBranch, endBranch, false, "its ended marker is not set"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			f.seedAgent() // its agent bead hooks nothing
			sessionName := f.host.sessionName(endRig, endPolecat)
			rec := session.SandboxRecord{Session: sessionName, Rig: endRig, Polecat: endPolecat, Gateway: "gw1", Branch: tt.recBranch}
			f.host.sandboxEndedMarker = func(string, string) (bool, error) { return tt.markerSet, nil }
			copied, deleted := 0, 0
			f.host.sandboxOutboxCopy = func(string, session.SandboxRecord) error { copied++; return nil }
			f.host.sandboxDeleter = func(string, session.SandboxRecord) error { deleted++; return nil }

			if why := f.host.rejectedBranchEnd(tt.branch, "")("test", sessionName, rec); why != tt.want {
				t.Errorf("the end answered %q, want %q", why, tt.want)
			}
			if copied != 0 || deleted != 0 {
				t.Errorf("end steps: copied %d, deleted %d, want neither", copied, deleted)
			}
		})
	}
}

// The seat a rejected work belongs to is the Worker's own name, and no seat at
// all for a crew branch, an empty or blank Worker, or a name no sandbox seat may
// hold: a rejection never deletes a sandbox that is not the rejected seat's
// (gt-q9hdm3).
func TestRejectedSandboxSeatNamesThePolecat(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		branch string
		worker string
		want   string
		wantOK bool
	}{
		{"a polecat branch with a valid worker", endBranch, endPolecat, endPolecat, true},
		{"a crew branch", "crew/" + endPolecat + "/gt-n4xq8+x1", endPolecat, "", false},
		{"an empty worker", endBranch, "", "", false},
		{"a blank worker", endBranch, "  ", "", false},
		{"a name CheckSandboxSeatNames refuses", endBranch, "../" + endPolecat, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := rejectedSandboxSeat(endRig, land.Work{Branch: tt.branch, Worker: tt.worker})
			if got != tt.want || ok != tt.wantOK {
				t.Errorf("rejectedSandboxSeat(%q, branch %q worker %q) = %q, %v, want %q, %v",
					endRig, tt.branch, tt.worker, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

// A rejected seat with no live session answers its readable record; a seat with no record answers false, and neither logs (gt-a6dc64).
func TestRejectedSeatRecordAnswersTheSeatsRecord(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	if got, ok, absent := f.host.rejectedSeatRecord(endRig, endPolecat); got != (session.SandboxRecord{}) || ok || !absent {
		t.Errorf("rejectedSeatRecord = %+v, %v, absent %v; want no record, false, absent", got, ok, absent)
	}
	rec := session.SandboxRecord{Session: "gt-agate", Rig: endRig, Polecat: endPolecat, Gateway: "gw1"}
	f.host.d.readSandboxRecord = func(string, string) (session.SandboxRecord, bool, error) { return rec, true, nil }
	if got, ok, absent := f.host.rejectedSeatRecord(endRig, endPolecat); got != rec || !ok || absent {
		t.Errorf("rejectedSeatRecord = %+v, %v, absent %v; want the seat's record", got, ok, absent)
	}
	if logs.Len() != 0 {
		t.Errorf("logged %q, want nothing", logs.String())
	}
}

// A rejected seat whose session is live, unaskable, or whose record cannot be
// read answers false and logs one line naming the seat and that row's reason.
func TestRejectedSeatRecordKeepsTheSeatForThePatrol(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		live  bool
		probe error
		want  string
	}{
		{"a live session", true, nil, "its session is still live"},
		{"a session probe error", false, errors.New("timed out"), "cannot ask tmux whether its session is live"},
		{"a record that cannot be read", false, nil, "its sandbox record cannot be read"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newSeatEndFake(t)
			if tt.live {
				f.host.d.tmux.(*fakeTmux).addSession(f.host.sessionName(endRig, endPolecat), "claude", testEpoch)
			}
			f.host.d.tmux.(*fakeTmux).hasErr = tt.probe
			f.host.d.readSandboxRecord = func(string, string) (session.SandboxRecord, bool, error) {
				return session.SandboxRecord{}, false, errors.New("bad json")
			}
			var logs strings.Builder
			f.host.d.logger = log.New(&logs, "", 0)
			_, answered, absent := f.host.rejectedSeatRecord(endRig, endPolecat)
			if answered || absent || !strings.Contains(logs.String(), endRig+"/"+endPolecat) || !strings.Contains(logs.String(), tt.want) || strings.Count(logs.String(), "\n") != 1 {
				t.Errorf("rejectedSeatRecord answered %v, absent %v; log = %q, want false, not absent and one line naming %s/%s with %q", answered, absent, logs.String(), endRig, endPolecat, tt.want)
			}
		})
	}
}

// A rejected seat whose session has ended and whose held sandbox's ended
// marker is set has that sandbox deleted at the rejection, with its record:
// the record is younger than sandboxRecordGrace, so it is the rejection, not
// the patrol, that ends it, and the log says the delete happened there
// (gt-l6ekgh).
func TestRejectedSeatSandboxIsDeletedWhenItsSeatHasEnded(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent() // its agent bead hooks nothing
	sessionName := f.host.sessionName(endRig, endPolecat)
	if err := session.WriteSandboxRecord(f.town, session.SandboxRecord{
		Session: sessionName, Rig: endRig, Polecat: endPolecat, Gateway: "gw1",
		Branch: endBranch, CreatedAt: time.Now().Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	f.host.sandboxEndedMarker = func(string, string) (bool, error) { return true, nil }
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)

	f.host.endRejectedSeatSandbox(endRig, endPolecat, endBranch, "")

	if want := []string{sessionName}; !reflect.DeepEqual(f.deleted, want) {
		t.Fatalf("sandboxes deleted at the rejection = %v, want %v", f.deleted, want)
	}
	if _, ok, err := session.ReadSandboxRecord(f.town, sessionName); err != nil || ok {
		t.Errorf("sandbox record after the rejection: read %v with error %v, want it removed", ok, err)
	}
	got := logs.String()
	if !strings.Contains(got, endRig+"/"+endPolecat) || !strings.Contains(got, "deleted its held sandbox at the rejection") {
		t.Errorf("log = %q, want a line naming %s/%s and the delete at the rejection", got, endRig, endPolecat)
	}
}

// A rejected seat keeps its held sandbox for the patrol when its record names
// another branch or its session is still live: no deleter runs, the record
// stays, and the log names the seat. A branch mismatch also names both branches,
// so an operator can see the sandbox is a later seat's (gt-l6ekgh).
func TestRejectedSeatSandboxIsKeptForThePatrol(t *testing.T) {
	t.Parallel()
	const otherBranch = "polecat/agate/gt-other+x1"
	tests := []struct {
		name         string
		recBranch    string
		live         bool
		wantBothRefs bool
	}{
		{"a record naming another branch", otherBranch, false, true},
		{"a live session", endBranch, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			f.seedAgent() // its agent bead hooks nothing
			sessionName := f.host.sessionName(endRig, endPolecat)
			if err := session.WriteSandboxRecord(f.town, session.SandboxRecord{
				Session: sessionName, Rig: endRig, Polecat: endPolecat, Gateway: "gw1",
				Branch: tt.recBranch, CreatedAt: time.Now(),
			}); err != nil {
				t.Fatal(err)
			}
			if tt.live {
				f.host.d.tmux.(*fakeTmux).addSession(sessionName, "claude", testEpoch)
			}
			f.host.sandboxEndedMarker = func(string, string) (bool, error) { return true, nil }
			var logs strings.Builder
			f.host.d.logger = log.New(&logs, "", 0)

			f.host.endRejectedSeatSandbox(endRig, endPolecat, endBranch, "")

			if len(f.deleted) != 0 {
				t.Errorf("sandboxes deleted = %v, want none for the patrol", f.deleted)
			}
			if _, ok, err := session.ReadSandboxRecord(f.town, sessionName); err != nil || !ok {
				t.Errorf("sandbox record after the rejection: read %v with error %v, want it kept", ok, err)
			}
			got := logs.String()
			if !strings.Contains(got, endRig+"/"+endPolecat) {
				t.Errorf("log = %q, want it naming %s/%s", got, endRig, endPolecat)
			}
			if tt.wantBothRefs && (!strings.Contains(got, otherBranch) || !strings.Contains(got, endBranch)) {
				t.Errorf("log = %q, want it naming both branches %q and %q", got, otherBranch, endBranch)
			}
		})
	}
}

// A rejected polecat's seat end runs off the landing's goroutine through the
// seat-end accounting: the seam is called once with the rig, the worker, the
// branch and the rejected bead, while a crew branch and a stopping daemon start
// nothing (gt-i1hxzr, gt-8vko7e).
func TestStartRejectedSandboxEndNamesTheSeat(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		work land.Work
		stop bool
		want []string
	}{
		{"a polecat's work", land.Work{Worker: endPolecat, Branch: endBranch, BeadID: endBead}, false, []string{endRig + "|" + endPolecat + "|" + endBranch + "|" + endBead}},
		{"a crew branch", land.Work{Worker: endPolecat, Branch: "crew/" + endPolecat + "/gt-n4xq8+x1", BeadID: endBead}, false, nil},
		{"a stopping daemon", land.Work{Worker: endPolecat, Branch: endBranch, BeadID: endBead}, true, nil},
	}
	for _, tt := range tests {
		d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(io.Discard, "", 0)}
		if tt.stop {
			d.beginSandboxSeatEndStop()
		}
		var calls []string
		d.endRejectedSandbox = func(rig, name, branch, bead string) { calls = append(calls, rig+"|"+name+"|"+branch+"|"+bead) }
		d.startRejectedSandboxEnd(endRig, tt.work)
		waitSeatEndCycles(t, d)
		if !reflect.DeepEqual(calls, tt.want) {
			t.Errorf("%s: seam calls = %v, want %v", tt.name, calls, tt.want)
		}
	}
}

// With no seam the rejected end runs sandboxSeatEndHost().endRejectedSeatSandbox:
// a rejected seat with no sandbox record finishes and nothing panics (gt-i1hxzr).
func TestRejectedSandboxEndDefaultsToTheSeatEndHost(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	f.host.d.startRejectedSandboxEnd(endRig, land.Work{Worker: endPolecat, Branch: endBranch})
	waitSeatEndCycles(t, f.host.d)
	if got := logs.String(); strings.Contains(got, "panicked") {
		t.Errorf("log = %q, want no panic line for a seat with no sandbox record", got)
	}
}

func rejectedClaimedSeat(t *testing.T, assignee string) *seatEndFake {
	f := newSeatEndFake(t)
	f.seatFields.AgentState, f.seatFields.HookBead = "working", endBead
	f.seedAgent()
	f.agentDB.Seed(beads.Issue{ID: endBead, Title: "work", Status: "open", Assignee: assignee})
	f.host.sandboxEndedMarker = func(string, string) (bool, error) { return true, nil }
	rec := session.SandboxRecord{Session: f.host.sessionName(endRig, endPolecat), Rig: endRig, Polecat: endPolecat, Gateway: "gw1", Branch: endBranch, CreatedAt: time.Now().Add(-time.Minute)}
	if err := session.WriteSandboxRecord(f.town, rec); err != nil {
		t.Fatal(err)
	}
	return f
}

// After the rejection end deletes the sandbox, a seat whose work bead is open
// and unassigned gives up its claim, and the reap's own `claim on <bead>
// released` is the only line the clear adds (gt-nayme0).
func TestRejectedEndClearsTheSeatsClaim(t *testing.T) {
	t.Parallel()
	f := rejectedClaimedSeat(t, "")
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	f.host.endRejectedSeatSandbox(endRig, endPolecat, endBranch, endBead)
	if rec, err := f.host.AgentRecord(endRig, endPolecat); err != nil || rec.HookBead != "" {
		t.Errorf("seat claim after the rejection = %q, %v; want it cleared", rec.HookBead, err)
	}
	got := logs.String()
	if n := strings.Count(got, "claim on "+endBead+" released"); n != 1 {
		t.Errorf("log = %q, want one `claim on %s released` line, got %d", got, endBead, n)
	}
	if strings.Contains(got, "cleared its claim after deleting its sandbox") {
		t.Errorf("log = %q, want no second line for the clear", got)
	}
}

// A clear that fails after the delete logs one line naming the seat; the
// failure changes nothing else (gt-nayme0).
func TestRejectedEndLogsAFailedClear(t *testing.T) {
	t.Parallel()
	f := rejectedClaimedSeat(t, "")
	// The deleter deletes the sandbox as the fixture does and then breaks the
	// seat's intent record, so the clear that follows cannot read the claim. A
	// record broken earlier would keep the sandbox and never reach the clear.
	f.host.sandboxDeleter = func(_ string, rec session.SandboxRecord) error {
		f.deleted = append(f.deleted, rec.Session)
		f.brokenRecord()
		return nil
	}
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	f.host.endRejectedSeatSandbox(endRig, endPolecat, endBranch, endBead)
	got := logs.String()
	if !strings.Contains(got, "cannot clear its claim") || !strings.Contains(got, endRig+"/"+endPolecat) {
		t.Errorf("log = %q, want a failed-clear line naming %s/%s", got, endRig, endPolecat)
	}
}

// The claim stays unless the delete, the unassigned bead and the gateway's absence all hold (gt-nayme0).
func TestRejectedEndKeepsTheClaim(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		ended    bool
		assignee string
		exists   bool
	}{
		{"the delete did not happen", false, "", false},
		{"the work bead is still the seat's", true, endRig + "/polecats/" + endPolecat, false},
		{"the gateway still has the sandbox", true, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := rejectedClaimedSeat(t, tt.assignee)
			f.host.sandboxEndedMarker = func(string, string) (bool, error) { return tt.ended, nil }
			f.host.sandboxExists = func(string, string) (bool, error) { return tt.exists, nil }
			f.host.endRejectedSeatSandbox(endRig, endPolecat, endBranch, endBead)
			if rec, err := f.host.AgentRecord(endRig, endPolecat); err != nil || rec.HookBead != endBead {
				t.Errorf("seat claim after the rejection = %q, %v; want %q kept", rec.HookBead, err, endBead)
			}
		})
	}
}

// A rejected end records clean for a deleted sandbox and nothing for a kept one;
// a recorded status stays, and a record that cannot be read or written logs one
// line and leaves the record as it was (gt-e60dy6).
func TestRejectedEndRecordsCleanCleanup(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, status, want, logLine string
		ended, broken, failWrite    bool
	}{
		{"a deleted sandbox records clean", "", string(polecat.CleanupClean), "", true, false, false},
		{"a kept sandbox records nothing", "", "", "", false, false, false},
		{"a recorded status is not overwritten", string(polecat.CleanupUnpushed), string(polecat.CleanupUnpushed), "", true, false, false},
		{"a broken record logs one line", "", "", "rejected seat " + endRig + "/" + endPolecat + ": cannot read its intent record", true, true, false},
		{"a failed cleanup-status write logs one line", "", "", "rejected seat " + endRig + "/" + endPolecat + ": cannot record its cleanup status", true, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := rejectedClaimedSeat(t, "")
			writeSeatRecordFacts(t, f.town, endRig, endPolecat, beads.AgentFields{CleanupStatus: tt.status}, "")
			seat := intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: endPolecat}
			f.host.sandboxEndedMarker = func(string, string) (bool, error) { return tt.ended, nil }
			var brokenBytes []byte
			if tt.broken {
				f.host.sandboxDeleter = func(_ string, rec session.SandboxRecord) error {
					f.deleted = append(f.deleted, rec.Session)
					f.brokenRecord()
					b, err := os.ReadFile(seat.Path(f.town))
					if err != nil {
						t.Fatalf("reading the broken record: %v", err)
					}
					brokenBytes = b
					return nil
				}
			}
			if tt.failWrite {
				f.host.setCleanupStatus = func(string, intent.Seat, string, string, time.Time) error {
					return errors.New("disk full")
				}
			}
			var logs strings.Builder
			f.host.d.logger = log.New(&logs, "", 0)
			f.host.endRejectedSeatSandbox(endRig, endPolecat, endBranch, endBead)
			if deleted := len(f.deleted) == 1; deleted != tt.ended {
				t.Errorf("sandbox deleted = %v, want %v", deleted, tt.ended)
			}
			if tt.logLine != "" {
				if n := strings.Count(logs.String(), tt.logLine); n != 1 {
					t.Errorf("log = %q, want one line %q, got %d", logs.String(), tt.logLine, n)
				}
			}
			if tt.broken {
				after, err := os.ReadFile(seat.Path(f.town))
				if err != nil || string(after) != string(brokenBytes) {
					t.Errorf("record after the end = %q, %v; want the broken bytes %q untouched", after, err, brokenBytes)
				}
				return
			}
			rec, err := intent.Read(f.town, seat)
			if err != nil || rec.CleanupStatus != tt.want || rec.TurnState != "" {
				t.Errorf("record = status %q, turn state %q, err %v; want status %q and no turn state", rec.CleanupStatus, rec.TurnState, err, tt.want)
			}
		})
	}
}

// A rejected seat with no sandbox record is freed only when its intent record
// still hooks the rejected bead: that seat loses its claim and records clean;
// every other answer changes nothing (gt-3omogk).
func TestRejectedEndWithoutASandboxRecord(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, hook, state, bead   string
		live, broken, wantRelease bool
		probe, readErr            error
		wantHook, wantCleanup     string
	}{
		{"the rejected bead", endBead, "working", endBead, false, false, true, nil, nil, "", string(polecat.CleanupClean)},
		{"another bead", "gt-other1", "working", endBead, false, false, false, nil, nil, "gt-other1", ""},
		{"no hook", "", "done", endBead, false, false, false, nil, nil, "", ""},
		{"an empty rejected bead", "", "done", "", false, false, false, nil, nil, "", ""},
		{"a live session", endBead, "working", endBead, true, false, false, nil, nil, endBead, ""},
		{"a probe error", endBead, "working", endBead, false, false, false, errors.New("timed out"), nil, endBead, ""},
		{"an unreadable sandbox record", endBead, "working", endBead, false, false, false, nil, errors.New("bad json"), endBead, ""},
		{"an unreadable intent record", "", "done", endBead, false, true, false, nil, nil, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			f.seatFields.AgentState, f.seatFields.HookBead, f.seatFields.CleanupStatus = tt.state, tt.hook, ""
			f.seedAgent()
			if tt.hook != "" {
				f.agentDB.Seed(beads.Issue{ID: tt.hook, Title: "work", Status: "open", Assignee: ""})
			}
			if tt.live {
				f.host.d.tmux.(*fakeTmux).addSession(f.host.sessionName(endRig, endPolecat), "claude", testEpoch)
			}
			if tt.probe != nil {
				f.host.d.tmux.(*fakeTmux).hasErr = tt.probe
			}
			if tt.readErr != nil {
				f.host.d.readSandboxRecord = func(string, string) (session.SandboxRecord, bool, error) {
					return session.SandboxRecord{}, false, tt.readErr
				}
			}
			seat := intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: endPolecat}
			var before []byte
			if tt.broken {
				f.brokenRecord()
				b, err := os.ReadFile(seat.Path(f.town))
				if err != nil {
					t.Fatal(err)
				}
				before = b
			}
			var logs strings.Builder
			f.host.d.logger = log.New(&logs, "", 0)

			f.host.endRejectedSeatSandbox(endRig, endPolecat, endBranch, tt.bead)

			got := logs.String()
			if tt.broken {
				if n := strings.Count(got, "\n"); n != 1 || !strings.Contains(got, endRig+"/"+endPolecat) {
					t.Errorf("log = %q, want one line naming %s/%s", got, endRig, endPolecat)
				}
				if after, err := os.ReadFile(seat.Path(f.town)); err != nil || string(after) != string(before) {
					t.Errorf("record after the rejection = %q, %v; want it untouched", after, err)
				}
				return
			}
			if released := strings.Contains(got, "claim on "+tt.hook+" released"); released != tt.wantRelease {
				t.Errorf("release line present = %v, want %v (log %q)", released, tt.wantRelease, got)
			}
			rec, err := intent.Read(f.town, seat)
			if err != nil {
				t.Fatalf("reading the record after the rejection: %v", err)
			}
			if rec.SlungBead != tt.wantHook || rec.WorkBead != "" || rec.CleanupStatus != tt.wantCleanup {
				t.Errorf("record after the rejection = slung %q, work %q, cleanup %q; want slung %q, no work, cleanup %q",
					rec.SlungBead, rec.WorkBead, rec.CleanupStatus, tt.wantHook, tt.wantCleanup)
			}
		})
	}
}
