package daemon

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
)

// gt-2u8gsj moved the sandbox seat end's decision onto the seat's intent
// record, and gt-04kuto removed the line that had shadowed the agent bead's
// hook beside it. The tests below drive the end, not a helper, so an end whose
// decision stopped asking for the record fails them.

// retiredHolding records the seat's intent record retired to stop while still
// naming workBead. An empty workBead is the record a landing leaves. The record
// answers the seat's fields now, so it carries the sandbox agent a sling records
// and the git state gt done leaves, as the fake's agent bead does (gt-cfv8te).
func (f *seatEndFake) retiredHolding(workBead string) {
	f.t.Helper()
	seat := intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: endPolecat}
	if workBead != "" {
		if err := intent.MarkSubmitted(f.town, seat, workBead, "test", testEpoch); err != nil {
			f.t.Fatal(err)
		}
	}
	if _, err := intent.Update(f.town, seat, func(r *intent.Record) error {
		r.Desired = intent.DesiredStop
		if r.Agent == "" {
			r.Agent = endSandboxIn
		}
		if r.CleanupStatus == "" {
			r.CleanupStatus = string(polecat.CleanupClean)
		}
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
}

// brokenRecord leaves a malformed intent record on the seat, the state a
// half-written file behind the record read leaves.
func (f *seatEndFake) brokenRecord() {
	f.t.Helper()
	path := intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: endPolecat}.Path(f.town)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// A record the end cannot read keeps the seat with the read's own failure,
// however many passes offer the end: the decision never falls back to the
// agent bead's hook, whose work the unreadable record may contradict
// (gt-2u8gsj).
func TestAgentBeadRetireSeatEndKeepsUnreadableRecord(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.brokenRecord()
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}

	for i := 0; i < 2; i++ {
		if f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
			t.Fatalf("pass %d removed the seat on a record it cannot read:\n%s", i, logs.String())
		}
	}
	if want := "kept: cannot read its agent bead: cannot read its intent record"; !strings.Contains(logs.String(), want) {
		t.Errorf("log does not keep the seat on the unreadable record (%q):\n%s", want, logs.String())
	}
}

// The seat end decides on the intent record's work bead, and on the agent
// bead's hook when the record names none (gt-2u8gsj). It compares the record
// against no hook: gt-04kuto removed that line.
func TestAgentBeadRetireSeatEndFollowsRecordWorkBead(t *testing.T) {
	t.Parallel()
	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	tests := []struct {
		name string
		// hook is the hook_bead the seat's agent bead carries.
		hook string
		// workBead is the work bead the seat's intent record names: empty is a
		// record the landing has cleared.
		workBead string
		landing  sandboxSeatLanding
		// wantRemoved is the decision; wantLine is the log line naming it.
		wantRemoved bool
		wantLine    string
	}{
		{
			name: "the agent bead's hook answers a record naming no work bead",
			hook: endBead, landing: landed,
			wantLine: "kept: hook_bead=" + endBead + " is still set",
		},
		{
			name:     "the record's work bead answers over an empty agent hook",
			workBead: endBead, landing: landed,
			wantLine: "kept: hook_bead=" + endBead + " is still set",
		},
		{
			name: "the record's work bead answers over the agent bead's other hook",
			hook: endBead, workBead: "gt-other", landing: landed,
			wantLine: "kept: hook_bead=gt-other is still set",
		},
		{
			name:    "a record and an agent bead that both name no work let the seat go",
			landing: landed, wantRemoved: true,
			wantLine: "removed its host directories: the seat is finished",
		},
		{
			name:     "an unlanded seat is kept on the record's work bead",
			workBead: endBead,
			wantLine: "kept: no landing record proves its work landed (unlanded)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			f.seatFields.HookBead = tt.hook
			f.seedAgent()
			f.retiredHolding(tt.workBead)
			var logs strings.Builder
			f.host.d.logger = log.New(&logs, "", 0)

			removed := f.host.endFinishedSandboxSeat(endRig, endPolecat, tt.landing)

			if removed != tt.wantRemoved {
				t.Fatalf("removed = %v, want %v:\n%s", removed, tt.wantRemoved, logs.String())
			}
			if !strings.Contains(logs.String(), tt.wantLine) {
				t.Errorf("the log does not name the decision %q:\n%s", tt.wantLine, logs.String())
			}
			// The end decides on the record alone, so even the row whose
			// record and hook disagree logs no comparison between them
			// (gt-04kuto).
			if got := strings.Count(logs.String(), "agentbead_shadow:"); got != 0 {
				t.Errorf("logged %d agentbead_shadow line(s), want none:\n%s", got, logs.String())
			}
		})
	}
}

// A record the end cannot read keeps the seat with the read's own failure: the
// helper's error is never a fallback to the agent bead's hook, whose work the
// unreadable record may contradict (gt-2u8gsj).
func TestAgentBeadRetireSeatEndWorkBeadUnreadable(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.brokenRecord()
	landing := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}

	end, unmeasured := f.host.measureSandboxSeatEnd(endRig, endPolecat, landing)

	if unmeasured == "" {
		t.Fatalf("the seat was measured on a record it cannot read: %+v", end)
	}
	want := "cannot read its intent record: reading seat facts for " + endRig + "/" + constants.RolePolecat + "/" + endPolecat
	if !strings.Contains(unmeasured, want) {
		t.Errorf("unmeasured = %q, want the read's failure named (%q)", unmeasured, want)
	}
}
