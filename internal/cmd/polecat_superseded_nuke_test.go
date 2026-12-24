package cmd

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/polecat"
)

// supersededNukeSeat is the Step 2 seat record: a branch naming the fixture's
// bead, with the fixture's seat directory as its clone.
func supersededNukeSeat(f *nukeE2E) func(string) (*polecat.Polecat, error) {
	return func(name string) (*polecat.Polecat, error) {
		return &polecat.Polecat{Name: name, Rig: nukeE2ERig, Branch: supersededSeatBranch, ClonePath: f.polecatAt}, nil
	}
}

// fakeSupersededJudge answers a host seat whose HEAD is a superseded head.
func fakeSupersededJudge(string, string) (string, land.WorkLandedVerdict, error) {
	return supersededSHA, land.WorkLandedVerdict{Reason: land.WorkLandedSuperseded}, nil
}

// The superseded-head ref through the whole nuke (gt-e2968o): a host seat's
// superseded head is written at its sha and the preserve push runs once; a
// sandbox seat writes no ref; a failed write logs one warning, and the push and
// its closing line still run.
func TestNukeSupersededHeadRefThroughTheWholeNuke(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                   string
		seat                   nukeSeatOrigin
		writeErr               error
		wantWrites, wantPushes int
		wantWarnings           int
	}{
		{name: "superseded head is written", seat: nukeE2EHostSeat, wantWrites: 1, wantPushes: 1},
		{name: "sandbox seat writes no ref", seat: func(string) (string, bool, error) { return "812bd897f00d3b4a", true, nil }},
		{name: "failed write logs one warning", seat: nukeE2EHostSeat, writeErr: errors.New("update-ref: lock held"),
			wantWrites: 1, wantPushes: 1, wantWarnings: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newNukeE2E(t)
			var wrote []string
			pushes := 0
			deps, out := preserveDeps(f, tt.seat, func(string) (preserveOutcome, error) {
				pushes++
				return preserveOutcome{RemoteRef: "origin/" + supersededSeatBranch}, nil
			})
			deps.Polecat = supersededNukeSeat(f)
			deps.SupersededHead = fakeSupersededJudge
			deps.WriteRef = func(ref, commit string) error {
				wrote = append(wrote, ref+" at "+commit)
				return tt.writeErr
			}
			if err := runPreserveNuke(f, deps); err != nil {
				t.Fatalf("nuke returned %v, want nil", err)
			}
			if len(wrote) != tt.wantWrites || (tt.wantWrites == 1 && wrote[0] != supersededRef+" at "+supersededSHA) {
				t.Errorf("ref writes = %q, want %d at %s", wrote, tt.wantWrites, supersededSHA)
			}
			if pushes != tt.wantPushes {
				t.Errorf("preserve push ran %d time(s), want %d", pushes, tt.wantPushes)
			}
			report := out.String()
			if n := strings.Count(report, "could not keep superseded head"); n != tt.wantWarnings {
				t.Errorf("report has %d ref-write warning(s), want %d:\n%s", n, tt.wantWarnings, report)
			}
			if tt.wantPushes == 1 && !strings.Contains(report, "preserved branch "+supersededSeatBranch+" as origin/"+supersededSeatBranch) {
				t.Errorf("report lost the closing branch line:\n%s", report)
			}
		})
	}
}
