package daemon

import (
	"errors"
	"log"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/git"
)

// TestSeatSubmissionUnreadCount: two passes whose origin read of the
// submission fails record a count of two carrying the error text, and the
// retry logs the seat and the error; a later pass that writes the block, or
// gets origin's refusal, clears the count (gt-qmwe3r).
func TestSeatSubmissionUnreadCount(t *testing.T) {
	t.Parallel()
	const otherHead = "fedcba9876543210fedcba9876543210fedcba98"
	readFailure := errors.New("could not resolve host: origin")
	tests := []struct {
		name string
		refs []git.RemoteRef
	}{
		{"a pass that writes the block", []git.RemoteRef{{Name: "refs/heads/" + endBranch, Hash: endSubmittedHead}}},
		{"a pass origin refuses", []git.RemoteRef{{Name: "refs/heads/" + endBranch, Hash: otherHead}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			seedSeatBead(t, f, "")
			writeSeatOutbox(t, f.town, seatOutboxSubmission(), "")
			var logs strings.Builder
			f.host.d.logger = log.New(&logs, "", 0)
			f.origin.originRefs, f.origin.originErr = nil, readFailure
			f.host.applySeatOutbox(endRig, endPolecat, endBead) // the first failed read
			f.host.applySeatOutbox(endRig, endPolecat, endBead) // the retried read, which fails again
			rec, ok, err := readAppliedSeatOutbox(f.town, endRig, endPolecat)
			if err != nil || !ok || rec.ReadFails != 2 || !strings.Contains(rec.ReadError, readFailure.Error()) {
				t.Fatalf("record = %+v (ok %v, err %v), want two failures carrying %q", rec, ok, err, readFailure)
			}
			if logged := logs.String(); !strings.Contains(logged, endRig+"/"+endPolecat) || !strings.Contains(logged, readFailure.Error()) {
				t.Errorf("retry log %q does not name the seat and the error", logged)
			}
			f.origin.originRefs, f.origin.originErr = tt.refs, nil
			if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
				t.Fatalf("clearing pass reason = %q, want none", reason)
			}
			rec, ok, err = readAppliedSeatOutbox(f.town, endRig, endPolecat)
			if err != nil || !ok || rec.ReadFails != 0 || rec.ReadError != "" {
				t.Errorf("record after the clearing pass = %+v (ok %v, err %v), want no failure", rec, ok, err)
			}
		})
	}
}
