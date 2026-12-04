package daemon

import (
	"errors"
	"os"
	"testing"

	"github.com/steveyegge/gastown/internal/session"
)

func endedSeatRecord() session.SandboxRecord {
	return session.SandboxRecord{Session: recordReapSession, Rig: "gastown", Polecat: "capable", Gateway: "gw"}
}

// A seat that names no bead is kept with no copy made (gt-soi3ie).
func TestApplyEndedSeatOutboxBlankBeadRefusesBeforeCopy(t *testing.T) {
	t.Parallel()
	for _, beadID := range []string{"", "  "} {
		r := newRecordReap(t, recordReapOpts{gateway: "gw"})
		if reason := r.host.applyEndedSeatOutbox(endedSeatRecord(), beadID); reason != endedSeatOutboxNoBeadReason {
			t.Errorf("applyEndedSeatOutbox(%q) reason = %q, want %q", beadID, reason, endedSeatOutboxNoBeadReason)
		}
		if len(r.copied) != 0 {
			t.Errorf("applyEndedSeatOutbox(%q) copied %d outbox(es), want none", beadID, len(r.copied))
		}
	}
}

// A failed copy keeps the seat, naming the copy failure (gt-c6tofd).
func TestApplyEndedSeatOutboxCopyErrorKeepsSeat(t *testing.T) {
	t.Parallel()
	r := newRecordReap(t, recordReapOpts{gateway: "gw", copyErr: errors.New("gateway refused the copy")})
	want := outboxNotCopiedReason + ": gateway refused the copy"
	if reason := r.host.applyEndedSeatOutbox(endedSeatRecord(), "gt-x"); reason != want {
		t.Errorf("applyEndedSeatOutbox reason = %q, want %q", reason, want)
	}
}

// A seat that wrote no outbox is not kept, and no outbox directory is made.
func TestApplyEndedSeatOutboxNoOutboxIsClear(t *testing.T) {
	t.Parallel()
	r := newRecordReap(t, recordReapOpts{gateway: "gw", noOutbox: true})
	if reason := r.host.applyEndedSeatOutbox(endedSeatRecord(), "gt-x"); reason != "" {
		t.Errorf("applyEndedSeatOutbox reason = %q, want \"\" for a seat that wrote no outbox", reason)
	}
	dir := session.SandboxOutboxCopyDir(r.town, "gastown", "capable")
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("outbox directory exists after a seat that wrote no outbox: stat err = %v", err)
	}
}
