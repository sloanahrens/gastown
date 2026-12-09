package daemon

import (
	"bytes"
	"errors"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/dashboard"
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
			wantLog = "sandbox seat end gastown/toast: deleted its sandbox at submission, its bead gt-hook waits to land\n" +
				"sandbox seat end gastown/toast: its usage record for bead gt-hook is not written: no transcript lister is wired, so its transcripts are not read\n"
		}
		rec := session.SandboxRecord{Session: "gt-sandbox", Rig: "gastown", Polecat: "toast"}
		if got := h.submittedSeatEnd(rec, "gt-hook", deleter); got != tc.wantKeep || calls != tc.wantCalls || logs.String() != wantLog {
			t.Errorf("%s: submittedSeatEnd = %q with %d deletes and log %q, want %q with %d deletes and log %q",
				tc.name, got, calls, logs.String(), tc.wantKeep, tc.wantCalls, wantLog)
		}
	}
}

// TestSubmittedSeatEndWritesTheUsageRecord: the sandbox delete takes the seat's
// transcript copy, and the usage record for its hooked bead is written from that
// copy once the sandbox is gone. A deleter that fails writes nothing and returns
// its reason, and a failed usage write is logged with the bead while the end
// still returns "" (gt-uufyer).
func TestSubmittedSeatEndWritesTheUsageRecord(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, wantKeep, wantEvents, wantLog string
		deleteErr, writeErr                 error
	}{
		{"deleted sandbox writes the usage record", "", "delete,usage", "wrote its usage record", nil, nil},
		{"deleter failure writes no record", "its sandbox is not deleted: gateway refused", "delete", "", errors.New("gateway refused"), nil},
		{"usage write failure names the bead", "", "delete,usage", "its usage record for bead gt-hook is not written: disk full", nil, errors.New("disk full")},
	} {
		town := t.TempDir()
		reg := session.NewPrefixRegistry()
		reg.Register("gt", "gastown")
		var logs bytes.Buffer
		d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(&logs, "", 0),
			clock: clockwork.NewFakeClockAt(start.Add(2 * time.Hour)), prefixRegistryFn: func() *session.PrefixRegistry { return reg }}
		db := beadsfake.New()
		if _, err := db.Create(beads.CreateOptions{ID: "gt-hook", Title: "gt-hook", Labels: []string{land.LabelReadyToLand}}); err != nil {
			t.Fatal(err)
		}
		h := &patrolScanHost{d: d, openRecoveryBeads: func([]string) beads.Client { return db }}
		// The seat's sandbox record is on disk when the end reads its start.
		if err := session.WriteSandboxRecord(town, session.SandboxRecord{Session: "gt-toast", Rig: "gastown", Polecat: "toast", CreatedAt: start}); err != nil {
			t.Fatal(err)
		}
		transcript := filepath.Join(town, "transcripts", "seat-session.jsonl")
		writeUsageTranscript(t, transcript, start.Add(time.Hour), seatCallLine("seat-session", 100, 50, 20))
		var events []string
		var written []dashboard.UsageRecord
		h.seatUsage = seatUsageHook{
			list: func(_, _ string) ([]string, error) { return []string{transcript}, nil },
			write: func(_ string, rec dashboard.UsageRecord, _ []string) error {
				events = append(events, "usage")
				written = append(written, rec)
				return tc.writeErr
			},
		}
		got := h.submittedSeatEnd(session.SandboxRecord{Session: "gt-toast", Rig: "gastown", Polecat: "toast"}, "gt-hook",
			func(string, session.SandboxRecord) error { events = append(events, "delete"); return tc.deleteErr })
		if got != tc.wantKeep || strings.Join(events, ",") != tc.wantEvents || (tc.wantLog != "" && !strings.Contains(logs.String(), tc.wantLog)) {
			t.Errorf("%s: end = %q, events %q, log %q; want %q, %q and a log holding %q",
				tc.name, got, strings.Join(events, ","), logs.String(), tc.wantKeep, tc.wantEvents, tc.wantLog)
		}
		if len(written) == 0 {
			continue
		}
		if len(written) != 1 || written[0].Bead != "gt-hook" || written[0].Rig != "gastown" ||
			written[0].Kind != dashboard.UsageKindWork || written[0].Class != dashboard.UsageClassPolecat || !written[0].Start.Equal(start) {
			t.Errorf("%s: usage records = %+v, want its hooked bead gt-hook for gastown from %s", tc.name, written, start)
		}
	}
}
