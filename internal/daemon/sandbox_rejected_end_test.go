package daemon

import (
	"testing"

	"github.com/steveyegge/gastown/internal/land"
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

	if why := f.host.rejectedBranchEnd(endBranch)("test", sessionName, rec); why != "" {
		t.Fatalf("the rejected branch's end answered %q, want the sandbox deleted", why)
	}
	if len(steps) != 2 || steps[0] != "copy" || steps[1] != "delete" {
		t.Fatalf("end steps = %q, want the outbox copied and then the sandbox deleted", steps)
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

			if why := f.host.rejectedBranchEnd(tt.branch)("test", sessionName, rec); why != tt.want {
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
