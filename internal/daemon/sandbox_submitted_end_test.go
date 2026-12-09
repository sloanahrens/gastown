package daemon

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/usageattrib"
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
			// No transcript is on the host, so no row reads the host's Claude config.
			seatUsage: seatUsageHook{list: func(string, string) ([]string, error) { return nil, nil }},
		}
		calls := 0
		deleter := func(string, session.SandboxRecord) error { calls++; return tc.deleteErr }
		if tc.noDeleter {
			deleter = nil
		}
		wantLog := ""
		if tc.wantKeep == "" {
			wantLog = "sandbox seat end gastown/toast: deleted its sandbox at submission, its bead gt-hook waits to land\n" +
				"sandbox seat end gastown/toast: its usage record for bead gt-hook is not written: " + errSeatNoTranscriptOnHost.Error() + "\n"
		}
		rec := session.SandboxRecord{Session: "gt-sandbox", Rig: "gastown", Polecat: "toast"}
		if got := h.submittedSeatEnd(rec, "gt-hook", deleter); got != tc.wantKeep || calls != tc.wantCalls || logs.String() != wantLog {
			t.Errorf("%s: submittedSeatEnd = %q with %d deletes and log %q, want %q with %d deletes and log %q",
				tc.name, got, calls, logs.String(), tc.wantKeep, tc.wantCalls, wantLog)
		}
	}
}

// subEndRowStore is the usage_records store a submitted seat's end writes its row to.
type subEndRowStore func(context.Context, beads.UsageRecordRow) error

func (s subEndRowStore) WriteUsageRecord(ctx context.Context, row beads.UsageRecordRow) error {
	return s(ctx, row)
}

// TestSubmittedSeatEndWritesTheUsageRecord: the delete leaves the seat's transcript
// copy, and the record for its hooked bead is written from it; a seat whose delete
// leaves no copy, and whose host lister finds none, writes no record. The start is
// the on-disk record's, not the caller's. Each refusal logs its reason, and the
// end returns "" once the sandbox is gone (gt-uufyer).
func TestSubmittedSeatEndWritesTheUsageRecord(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name                 string
		record, ledger       bool      // the sandbox record is on disk, or only the seat-end ledger holds its start
		noCopy               bool      // the delete takes no transcript copy, and the host's lister finds none
		callerStart          time.Time // the caller's record stamp; the on-disk record's start still wins
		deleteErr, rowErr    error
		wantKeep, wantEvents string
		wantRecord           bool
		wantUsage            string // the usage log line; PATH stands for the record file
	}{
		{name: "deleted sandbox writes the usage record", record: true, wantEvents: "delete,row", wantRecord: true,
			wantUsage: "wrote its usage record PATH for bead gt-hook"},
		{name: "the on-disk record's start wins over the caller's", record: true, callerStart: start.Add(time.Hour),
			wantEvents: "delete,row", wantRecord: true, wantUsage: "wrote its usage record PATH for bead gt-hook"},
		{name: "no transcript copy and none on the host writes no record", record: true, noCopy: true, wantEvents: "delete",
			wantUsage: "its usage record for bead gt-hook is not written: " + errSeatNoTranscriptOnHost.Error()},
		{name: "ledger names the start once the record is gone", ledger: true, wantEvents: "delete,row", wantRecord: true,
			wantUsage: "wrote its usage record PATH for bead gt-hook"},
		{name: "unknown start writes no record", wantEvents: "delete",
			wantUsage: "its usage record for bead gt-hook is not written: " + errNoSeatStart.Error()},
		{name: "deleter failure writes no record", record: true, deleteErr: errors.New("gateway refused"),
			wantKeep: "its sandbox is not deleted: gateway refused", wantEvents: "delete"},
		{name: "usage row failure names the bead", record: true, rowErr: errors.New("disk full"), wantEvents: "delete,row", wantRecord: true,
			wantUsage: "wrote its usage record PATH for bead gt-hook, but its usage_records row is not written: disk full"},
	} {
		town := t.TempDir()
		reg := session.NewPrefixRegistry()
		reg.Register("gt", "gastown")
		var logs bytes.Buffer
		var events []string
		var rows []beads.UsageRecordRow
		store := subEndRowStore(func(_ context.Context, row beads.UsageRecordRow) error {
			events = append(events, "row")
			rows = append(rows, row)
			return tc.rowErr
		})
		d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(&logs, "", 0), clock: clockwork.NewFakeClockAt(start.Add(2 * time.Hour)),
			prefixRegistryFn: func() *session.PrefixRegistry { return reg }, openUsageRecords: func() usageRecordStore { return store }}
		db := beadsfake.New()
		if _, err := db.Create(beads.CreateOptions{ID: "gt-hook", Title: "gt-hook", Labels: []string{land.LabelReadyToLand}}); err != nil {
			t.Fatal(err)
		}
		h := &patrolScanHost{d: d, openRecoveryBeads: func([]string) beads.Client { return db }}
		if tc.noCopy {
			// The host's lister finds no transcript either, so the seat has none to
			// read and writes no record.
			h.seatUsage = seatUsageHook{list: func(string, string) ([]string, error) { return nil, nil }}
		}
		if tc.record {
			if err := session.WriteSandboxRecord(town, session.SandboxRecord{Session: "gt-toast", Rig: "gastown", Polecat: "toast", CreatedAt: start}); err != nil {
				t.Fatal(err)
			}
		}
		if tc.ledger {
			writeSeatLedgerText(t, town, `{"session":"gt-toast","rig":"gastown","polecat":"toast","created_at":"2026-12-09T10:00:00Z","ended_at":"2026-12-09T13:00:00Z"}`+"\n")
		}
		// The delete takes the copy of the seat's transcripts before it removes the sandbox.
		copyDir := filepath.Join(session.SandboxTranscriptCopyDir(town, "gastown", "toast"), session.SandboxTranscriptFolder("gastown", "toast"))
		deleter := func(string, session.SandboxRecord) error {
			events = append(events, "delete")
			if !tc.noCopy {
				writeUsageTranscript(t, filepath.Join(copyDir, "seat-session.jsonl"), start.Add(time.Hour), seatCallLine("seat-session", 100, 50, 20))
			}
			return tc.deleteErr
		}
		got := h.submittedSeatEnd(session.SandboxRecord{Session: "gt-toast", Rig: "gastown", Polecat: "toast", CreatedAt: tc.callerStart}, "gt-hook", deleter)
		recordPath := usageattrib.WorkRecordPath(filepath.Join(constants.TownRuntimePath(town), "usage"), "gt-hook")
		wantLog := ""
		if tc.wantKeep == "" {
			wantLog = "sandbox seat end gastown/toast: deleted its sandbox at submission, its bead gt-hook waits to land\n"
		}
		if tc.wantUsage != "" {
			wantLog += "sandbox seat end gastown/toast: " + strings.ReplaceAll(tc.wantUsage, "PATH", recordPath) + "\n"
		}
		_, statErr := os.Stat(recordPath)
		if got != tc.wantKeep || strings.Join(events, ",") != tc.wantEvents || logs.String() != wantLog || (statErr == nil) != tc.wantRecord {
			t.Errorf("%s: end = %q, events %q, log %q, record file present %v; want %q, events %q, log %q, present %v",
				tc.name, got, strings.Join(events, ","), logs.String(), statErr == nil, tc.wantKeep, tc.wantEvents, wantLog, tc.wantRecord)
		}
		if tc.wantRecord {
			if len(rows) != 1 {
				t.Errorf("%s: usage rows = %+v, want one for gt-hook", tc.name, rows)
			} else if r := rows[0].Record; r.Bead != "gt-hook" || !r.Start.Equal(start) ||
				r.Seat == nil || *r.Seat != "toast" || r.Class != dashboard.UsageClassPolecat || !r.Complete {
				t.Errorf("%s: usage row = %+v, want bead gt-hook, start %s, seat toast, class %s, complete",
					tc.name, rows[0], start, dashboard.UsageClassPolecat)
			}
		}
	}
}
