package daemon

import (
	"errors"
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/session"
)

// TestEndHeldSandboxWithRejectedBead pins a seat hooked to the bead a rejected
// landing left it on (gt-hcccy1): that hook does not keep the sandbox, so the
// outbox is copied and the sandbox deleted. A failed copy keeps it with no delete.
// An applied outbox would show as a second copy before the delete.
func TestEndHeldSandboxWithRejectedBead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		copyErr   error
		wantWhy   string
		wantSteps []string
	}{
		{"a hook naming the rejected bead frees the seat after the copy", nil, "", []string{"copy", "delete"}},
		{"a failed copy keeps the seat with the copy's reason", errors.New("gateway refused the copy"), outboxNotCopiedReason + ": gateway refused the copy", []string{"copy"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			f.seatFields.AgentState = "working"
			f.seatFields.HookBead = endBead
			f.seedAgent()
			sessionName := f.host.sessionName(endRig, endPolecat)
			rec := session.SandboxRecord{Session: sessionName, Rig: endRig, Polecat: endPolecat, Gateway: "gw1", Branch: endBranch}
			f.host.sandboxEndedMarker = func(string, string) (bool, error) { return true, nil }
			var steps []string
			f.host.sandboxOutboxCopy = func(string, session.SandboxRecord) error { steps = append(steps, "copy"); return tt.copyErr }
			f.host.sandboxDeleter = func(string, session.SandboxRecord) error { steps = append(steps, "delete"); return nil }
			if why := f.host.endHeldSandboxWith("test", sessionName, rec, true, endBead); why != tt.wantWhy {
				t.Errorf("the end answered %q, want %q", why, tt.wantWhy)
			}
			if !reflect.DeepEqual(steps, tt.wantSteps) {
				t.Errorf("end steps = %q, want %q", steps, tt.wantSteps)
			}
		})
	}
}
