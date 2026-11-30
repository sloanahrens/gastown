package daemon

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
)

// gt-xoj72t: the sandbox seat end read the agent bead's hook beside the seat's
// intent record so the shadow window could measure the fact the decision moved
// onto; gt-2u8gsj moved the decision there. The tests below drive the end, not
// the comparison helper, so an end whose decision stopped asking for the record
// fails them.

// retiredHolding records the seat's intent record retired to stop while still
// naming workBead: the record whose work bead the shadow compares against the
// bead's hook. An empty workBead is the record a landing leaves.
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
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
}

// brokenRecord leaves a malformed intent record on the seat, the state a
// half-written file behind the shadow's read leaves.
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

// A seat whose intent record cannot be read is logged once and decides
// nothing: the shadow's read fails closed, so the seat end keeps the seat on
// the record it cannot read, exactly as it did before the shadow asked.
func TestAgentBeadRetireSeatEndShadowUnreadableRecord(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.brokenRecord()
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}

	for i := 0; i < 2; i++ {
		f.host.endFinishedSandboxSeat(endRig, endPolecat, landed)
	}
	want := "agentbead_shadow: " + endRig + "/" + endPolecat + " hook unreadable intent record"
	if got := strings.Count(logs.String(), want); got != 1 {
		t.Fatalf("logged the unreadable record %d time(s) over two end passes, want once:\n%s", got, logs.String())
	}
	if want := "kept: cannot read its intent record"; !strings.Contains(logs.String(), want) {
		t.Errorf("log does not keep the seat on the unreadable record (%q):\n%s", want, logs.String())
	}
}

// A seat whose intent record and agent bead name different hooks logs the
// disagreement once, however many passes offer the seat's end: the end is
// retried on every heartbeat and on every pending record, and the shadow
// window it feeds is days, so a line per pass would bury the disagreement the
// overseer reads for.
func TestAgentBeadRetireSeatEndShadowLogsHookOnce(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seatFields.HookBead = endBead
	f.seedAgent()
	f.retiredHolding("gt-intent")
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}

	for i := 0; i < 3; i++ {
		f.host.endFinishedSandboxSeat(endRig, endPolecat, landed)
	}
	want := "agentbead_shadow: " + endRig + "/" + endPolecat + " hook intent=gt-intent bead=" + endBead
	if got := strings.Count(logs.String(), want); got != 1 {
		t.Fatalf("logged the hook disagreement %d time(s) over three end passes, want once:\n%s", got, logs.String())
	}
}

// The seat end decides on the intent record's work bead (P2.2c of the plan),
// and on the agent bead's hook when the record names none: the shadow window
// showed the two agree, so the record answers the decision and the hook is the
// fallback gt-2u8gsj keeps. The shadow line still measures the hook beside the
// record until gt-04kuto removes it.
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
			// The shadow still measures the record against the hook, so each
			// disagreement leaves exactly one line and an agreement none.
			if tt.hook == tt.workBead {
				if got := strings.Count(logs.String(), "agentbead_shadow:"); got != 0 {
					t.Errorf("logged %d shadow line(s) with no disagreement, want none:\n%s", got, logs.String())
				}
				return
			}
			want := "agentbead_shadow: " + endRig + "/" + endPolecat + " hook intent=" + tt.workBead + " bead=" + tt.hook
			if got := strings.Count(logs.String(), want); got != 1 {
				t.Errorf("logged %d line(s) naming the disagreement, want once (%q):\n%s", got, want, logs.String())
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
	want := "cannot read its intent record: read the seat facts of " + endRig + "/" + endPolecat
	if !strings.Contains(unmeasured, want) {
		t.Errorf("unmeasured = %q, want the read's failure named (%q)", unmeasured, want)
	}
}
