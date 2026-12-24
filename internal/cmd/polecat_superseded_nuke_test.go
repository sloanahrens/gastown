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

// A superseded head is kept locally, and its preserve push skipped, only when
// the kept ref is the local branch's tip (gt-6fnjsr). Every other case pushes as
// today: another verdict, a HEAD off the tip, a failed tip read, a failed write.
func TestNukeSupersededHeadSkipsThePushOnlyAtTheTip(t *testing.T) {
	t.Parallel()
	otherSHA := "fedcba9876543210fedcba9876543210fedcba98"
	tests := []struct {
		name                   string
		reason, tip            string
		tipErr, writeErr       error
		wantWrites, wantPushes int
	}{
		{name: "superseded at the tip is kept, not pushed", reason: land.WorkLandedSuperseded, tip: supersededSHA, wantWrites: 1},
		{name: "another verdict pushes", reason: land.WorkLandedByRef, tip: supersededSHA, wantPushes: 1},
		{name: "HEAD off the tip pushes", reason: land.WorkLandedSuperseded, tip: otherSHA, wantWrites: 1, wantPushes: 1},
		{name: "failed tip read pushes", reason: land.WorkLandedSuperseded, tipErr: errors.New("rev-parse: unknown ref"), wantWrites: 1, wantPushes: 1},
		{name: "failed ref write pushes", reason: land.WorkLandedSuperseded, tip: supersededSHA, writeErr: errors.New("update-ref: lock held"), wantWrites: 1, wantPushes: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newNukeE2E(t)
			var wrote []string
			pushes := 0
			deps, out := preserveDeps(f, nukeE2EHostSeat, func(string) (preserveOutcome, error) {
				pushes++
				return preserveOutcome{RemoteRef: "origin/" + supersededSeatBranch}, nil
			})
			deps.Polecat = supersededNukeSeat(f)
			deps.SupersededHead = func(string, string) (string, land.WorkLandedVerdict, error) {
				return supersededSHA, land.WorkLandedVerdict{Reason: tt.reason}, nil
			}
			deps.BranchTip = func(string) (string, error) { return tt.tip, tt.tipErr }
			deps.WriteRef = func(ref, commit string) error {
				wrote = append(wrote, ref+" at "+commit)
				return tt.writeErr
			}
			if err := runPreserveNuke(f, deps); err != nil {
				t.Fatalf("nuke returned %v, want nil", err)
			}
			if len(wrote) != tt.wantWrites {
				t.Errorf("ref writes = %q, want %d", wrote, tt.wantWrites)
			}
			if pushes != tt.wantPushes {
				t.Errorf("preserve push ran %d time(s), want %d", pushes, tt.wantPushes)
			}
			if tt.wantPushes > 0 {
				return
			}
			// The closing line names the kept ref and claims neither a remote copy nor
			// a landing-worker hand-off.
			report := out.String()
			if want := supersededSeatBranch + " is kept locally at " + supersededRef; !strings.Contains(report, want) {
				t.Errorf("report lacks the closing line %q:\n%s", want, report)
			}
			for _, banned := range []string{"had no remote copy to report", "preserved for the landing worker"} {
				if strings.Contains(report, banned) {
					t.Errorf("report says %q for a locally kept ref:\n%s", banned, report)
				}
			}
		})
	}
}
