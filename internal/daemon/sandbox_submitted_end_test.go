package daemon

import (
	"bytes"
	"errors"
	"log"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/session"
)

// TestSubmittedSeatEnd: only a bead wearing gt:ready-to-land with a deleter
// that succeeds deletes the sandbox and logs one line; every other row keeps it.
func TestSubmittedSeatEnd(t *testing.T) {
	t.Parallel()
	ready := []string{land.LabelReadyToLand}
	for _, tc := range []struct {
		name, wantKeep     string
		labels             []string
		readErr, deleteErr error
		noDeleter          bool
		wantCalls          int
	}{
		{name: "submitted bead deletes", labels: ready, wantCalls: 1},
		{name: "no label", wantKeep: "its hooked bead gt-hook does not wear gt:ready-to-land"},
		{name: "read error", labels: ready, readErr: errors.New("connection refused"), wantKeep: "cannot read its hooked bead gt-hook: connection refused"},
		{name: "nil deleter", labels: ready, noDeleter: true, wantKeep: "no sandbox deleter is linked, so its sandbox is kept"},
		{name: "deleter error", labels: ready, deleteErr: errors.New("gateway refused"), wantKeep: "its sandbox is not deleted: gateway refused", wantCalls: 1},
	} {
		db := beadsfake.New()
		if _, err := db.Create(beads.CreateOptions{ID: "gt-hook", Title: "gt-hook", Labels: tc.labels}); err != nil {
			t.Fatal(err)
		}
		db.FailWith("show", tc.readErr)
		var logs bytes.Buffer
		h := &patrolScanHost{
			d:                 &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(&logs, "", 0)},
			openRecoveryBeads: func([]string) beads.Client { return db },
		}
		calls := 0
		deleter := func(string, session.SandboxRecord) error { calls++; return tc.deleteErr }
		if tc.noDeleter {
			deleter = nil
		}
		wantLog := ""
		if tc.wantKeep == "" {
			wantLog = "sandbox seat end gastown/toast: deleted its sandbox at submission, its bead gt-hook waits to land\n"
		}
		rec := session.SandboxRecord{Session: "gt-sandbox", Rig: "gastown", Polecat: "toast"}
		if got := h.submittedSeatEnd(rec, "gt-hook", deleter); got != tc.wantKeep || calls != tc.wantCalls || logs.String() != wantLog {
			t.Errorf("%s: submittedSeatEnd = %q with %d deletes and log %q, want %q with %d deletes and log %q",
				tc.name, got, calls, logs.String(), tc.wantKeep, tc.wantCalls, wantLog)
		}
	}
}
