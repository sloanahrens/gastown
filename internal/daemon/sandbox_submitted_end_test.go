package daemon

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/supervisor"
	"github.com/steveyegge/gastown/internal/usageattrib"
	"github.com/stretchr/testify/require"
)

// TestSubmittedSeatEnd: a bead wearing gt:ready-to-land, or a closed bead
// without the label, deletes the sandbox through a deleter that succeeds and
// logs one line; every other row keeps it.
func TestSubmittedSeatEnd(t *testing.T) {
	t.Parallel()
	ready := []string{land.LabelReadyToLand}
	for _, tc := range []struct {
		name, status       string
		wantKeep           string
		wantDeleted        string
		labels             []string
		readErr, deleteErr error
		noDeleter          bool
		wantCalls          int
	}{
		{name: "submitted bead deletes", labels: ready, wantCalls: 1},
		{name: "closed bead without label deletes", status: string(beads.StatusClosed), wantCalls: 1,
			wantDeleted: "deleted its sandbox, its bead gt-hook is closed"},
		{name: "closed bead with label logs as submitted", labels: ready, status: string(beads.StatusClosed), wantCalls: 1},
		{name: "no label", wantKeep: "its hooked bead gt-hook does not wear gt:ready-to-land"},
		{name: "hooked bead without label keeps", status: string(beads.StatusHooked), wantKeep: "its hooked bead gt-hook does not wear gt:ready-to-land"},
		{name: "in progress bead without label keeps", status: string(beads.StatusInProgress), wantKeep: "its hooked bead gt-hook does not wear gt:ready-to-land"},
		{name: "read error", labels: ready, readErr: errors.New("connection refused"), wantKeep: "cannot read its hooked bead gt-hook: connection refused"},
		{name: "nil deleter", labels: ready, noDeleter: true, wantKeep: "no sandbox deleter is linked, so its sandbox is kept"},
		{name: "deleter error", labels: ready, deleteErr: errors.New("gateway refused"), wantKeep: "its sandbox is not deleted: gateway refused", wantCalls: 1},
	} {
		db := beadsfake.New()
		if _, err := db.Create(beads.CreateOptions{ID: "gt-hook", Title: "gt-hook", Labels: tc.labels}); err != nil {
			t.Fatal(err)
		}
		if tc.status != "" {
			status := tc.status
			if err := db.Update("gt-hook", beads.UpdateOptions{Status: &status}); err != nil {
				t.Fatal(err)
			}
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
			wantDeleted := "deleted its sandbox at submission, its bead gt-hook waits to land"
			if tc.wantDeleted != "" {
				wantDeleted = tc.wantDeleted
			}
			wantLog = "sandbox seat end gastown/toast: " + wantDeleted + "\n" +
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
// end returns "" once the sandbox is gone.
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

// movedOffGit is origin for a rework's old branch: the listing answers originRefs and each delete is recorded.
// PatchID and PatchIDVerbatim answer from their own maps, keyed "base head", and patchIDErr fails both;
// MergeBase records each first argument and answers pushStubGit's.
type movedOffGit struct {
	*pushStubGit
	deleteErr        error
	deletes          []string
	patchIDs         map[string]string
	patchIDVerbatims map[string]string
	patchIDErr       error
	mergeBases       []string
}

func (g *movedOffGit) DeleteRemoteBranchIfAt(_, branch, expectedHash string) error {
	g.deletes = append(g.deletes, branch+"@"+expectedHash)
	return g.deleteErr
}

func (g *movedOffGit) PatchID(base, head string) (string, error) {
	return g.patchID(g.patchIDs, base, head)
}

func (g *movedOffGit) PatchIDVerbatim(base, head string) (string, error) {
	return g.patchID(g.patchIDVerbatims, base, head)
}

func (g *movedOffGit) patchID(ids map[string]string, base, head string) (string, error) {
	if g.patchIDErr != nil {
		return "", g.patchIDErr
	}
	return ids[base+" "+head], nil
}

func (g *movedOffGit) MergeBase(a, b string) (string, error) {
	g.mergeBases = append(g.mergeBases, a)
	return g.pushStubGit.MergeBase(a, b)
}

// TestSubmittedSeatEndDeletesTheMovedOffBranch: the record's branch is deleted only at origin's tip when that tip is the bead's live rejected head, or that head rebased onto the target (the same verbatim patch-id); every row ends "".
func TestSubmittedSeatEndDeletesTheMovedOffBranch(t *testing.T) {
	t.Parallel()
	const oldBranch, newBranch, rejected, other, submitted, rebased = "polecat/toast/gt-hook+x1", "polecat/toast/gt-hook+x2", "1111111", "2222222", "3333333", "4444444"
	rejection := land.FormatRejectionNote(land.RejectionNote{Attempt: 1, Reason: "om requested changes", Branch: oldBranch, Target: "main", Head: rejected})
	ready := land.FormatReadyNote(land.Work{Branch: newBranch, Head: submitted, Target: "main", Worker: "toast"})
	both := rejection + "\n" + ready
	for _, tc := range []struct {
		name, recBranch, tip, notes, wantLog string
		deleteErr, tipErr, escalateErr       string
		// tipHeld: origin's tip is in the repository; headAbsent: the rejected head is not.
		// tipID and headID are the patch-ids of the tip's and the head's change
		// under PatchID; tipVerbatimID and headVerbatimID under PatchIDVerbatim.
		tipHeld, headAbsent                bool
		tipID, headID                      string
		tipVerbatimID, headVerbatimID      string
		fetchErr, mergeBaseErr, patchIDErr string
		// wantMergeBases is the number of MergeBase calls the change read makes, each for origin/main.
		wantMergeBases  int
		wantDeletes     []string
		wantEscalations int
		wantGitRepo     bool
	}{
		{name: "tip is the rejected head: deleted at it", recBranch: oldBranch, tip: rejected, notes: both, wantGitRepo: true,
			wantDeletes: []string{oldBranch + "@" + rejected}, wantLog: "deleted origin/" + oldBranch + " at " + rejected + ": the submitted head is " + submitted},
		{name: "tip is not the rejected head: kept, both shas logged, one escalation", recBranch: oldBranch, tip: other, notes: both, wantGitRepo: true,
			wantMergeBases: 2, wantEscalations: 1, wantLog: "its tip " + other + " is not the rejected head " + rejected},
		{name: "submission on the record's own branch deletes nothing", recBranch: newBranch, tip: rejected, notes: both},
		{name: "no rejection head deletes nothing and logs", recBranch: oldBranch, tip: rejected, notes: ready, wantLog: "names no rejected head"},
		{name: "origin without the branch deletes nothing", recBranch: oldBranch, notes: both, wantGitRepo: true, wantLog: "is already gone"},
		{name: "failed delete is logged and the ready mark stands", recBranch: oldBranch, tip: rejected, notes: both, wantGitRepo: true, deleteErr: "stale",
			wantDeletes: []string{oldBranch + "@" + rejected}, wantLog: "delete origin/" + oldBranch + ": stale (the ready mark stands)"},
		{name: "failed tip read keeps the branch and logs", recBranch: oldBranch, tip: rejected, notes: both, wantGitRepo: true, tipErr: "listing failed",
			wantLog: "cannot read its tip"},
		{name: "failed escalation filing keeps the branch and logs", recBranch: oldBranch, tip: other, notes: both, wantGitRepo: true,
			escalateErr: "notifier refused", wantMergeBases: 2, wantEscalations: 1, wantLog: "is not filed"},
		{name: "tip differs in sha and shares the rejected head's patch-id: deleted at the tip, no escalation", recBranch: oldBranch, tip: rebased,
			tipHeld: true, tipID: "p", headID: "p", tipVerbatimID: "p", headVerbatimID: "p", notes: both, wantGitRepo: true,
			wantMergeBases: 2, wantDeletes: []string{oldBranch + "@" + rebased}, wantLog: "deleted origin/" + oldBranch + " at " + rebased},
		{name: "rebased tip not held is fetched, then deleted at the tip", recBranch: oldBranch, tip: rebased,
			tipID: "p", headID: "p", tipVerbatimID: "p", headVerbatimID: "p", notes: both, wantGitRepo: true,
			wantMergeBases: 2, wantDeletes: []string{oldBranch + "@" + rebased}, wantLog: "deleted origin/" + oldBranch + " at " + rebased},
		{name: "patch-ids differ (a longer or amended attempt): kept, one escalation", recBranch: oldBranch, tip: rebased,
			tipHeld: true, tipID: "q", headID: "p", tipVerbatimID: "q", headVerbatimID: "p", notes: both, wantGitRepo: true,
			wantMergeBases: 2, wantEscalations: 1, wantLog: "its tip " + rebased + " is not the rejected head " + rejected},
		{name: "empty patch-ids are not the same change: kept, one escalation", recBranch: oldBranch, tip: rebased,
			tipHeld: true, notes: both, wantGitRepo: true,
			wantMergeBases: 2, wantEscalations: 1, wantLog: "its tip " + rebased + " is not the rejected head " + rejected},
		{name: "rejected head not held: kept, one escalation", recBranch: oldBranch, tip: rebased,
			tipHeld: true, headAbsent: true, tipID: "p", headID: "p", tipVerbatimID: "p", headVerbatimID: "p", notes: both, wantGitRepo: true,
			wantEscalations: 1, wantLog: "the rejected head " + rejected + " is not held"},
		{name: "failed fetch of the tip: kept, one escalation", recBranch: oldBranch, tip: rebased,
			tipID: "p", headID: "p", tipVerbatimID: "p", headVerbatimID: "p", fetchErr: "fetch refused", notes: both, wantGitRepo: true,
			wantEscalations: 1, wantLog: "cannot fetch its tip " + rebased},
		{name: "failed merge-base: kept, one escalation", recBranch: oldBranch, tip: rebased,
			tipHeld: true, tipID: "p", headID: "p", tipVerbatimID: "p", headVerbatimID: "p", mergeBaseErr: "no merge base", notes: both, wantGitRepo: true,
			wantMergeBases: 1, wantEscalations: 1, wantLog: "cannot read the change of its tip " + rebased},
		{name: "failed patch-id read: kept, one escalation", recBranch: oldBranch, tip: rebased,
			tipHeld: true, tipID: "p", headID: "p", tipVerbatimID: "p", headVerbatimID: "p", patchIDErr: "patch-id refused", notes: both, wantGitRepo: true,
			wantMergeBases: 1, wantEscalations: 1, wantLog: "cannot read the change of its tip " + rebased},
		{name: "stable patch-ids match but verbatim patch-ids differ (whitespace-only amendment): kept, one escalation", recBranch: oldBranch, tip: rebased,
			tipHeld: true, tipID: "p", headID: "p", tipVerbatimID: "q", headVerbatimID: "p", notes: both, wantGitRepo: true,
			wantMergeBases: 2, wantEscalations: 1, wantLog: "its tip " + rebased + " is not the rejected head " + rejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := beadsfake.New()
			if _, err := db.Create(beads.CreateOptions{ID: "gt-hook", Title: "gt-hook", Labels: []string{land.LabelReadyToLand}}); err != nil {
				t.Fatal(err)
			}
			if err := db.Update("gt-hook", beads.UpdateOptions{AppendNotes: tc.notes}); err != nil {
				t.Fatal(err)
			}
			var refs []git.RemoteRef
			if tc.tip != "" {
				refs = []git.RemoteRef{{Name: "refs/heads/" + tc.recBranch, Hash: tc.tip}}
			}
			origin := &movedOffGit{pushStubGit: &pushStubGit{originRefs: refs}}
			if tc.deleteErr != "" {
				origin.deleteErr = errors.New(tc.deleteErr)
			}
			if tc.tipErr != "" {
				origin.originErr = errors.New(tc.tipErr)
			}
			if tc.fetchErr != "" {
				origin.fetchErr = errors.New(tc.fetchErr)
			}
			if tc.mergeBaseErr != "" {
				origin.mergeBaseErr = errors.New(tc.mergeBaseErr)
			}
			if tc.patchIDErr != "" {
				origin.patchIDErr = errors.New(tc.patchIDErr)
			}
			origin.hasObject = map[string]bool{rejected: !tc.headAbsent}
			origin.hasObject[tc.tip] = tc.tipHeld
			origin.patchIDs = map[string]string{pushStubMergeBase + " " + tc.tip: tc.tipID, pushStubMergeBase + " " + rejected: tc.headID}
			origin.patchIDVerbatims = map[string]string{pushStubMergeBase + " " + tc.tip: tc.tipVerbatimID, pushStubMergeBase + " " + rejected: tc.headVerbatimID}
			escalations := notifyfake.New()
			if tc.escalateErr != "" {
				escalations.Fail(notifyfake.KindEscalate, errors.New(tc.escalateErr))
			}
			var logs bytes.Buffer
			var gitPaths []string
			town := t.TempDir()
			h := &patrolScanHost{
				d: &Daemon{config: &Config{TownRoot: town}, logger: log.New(&logs, "", 0), notifier: escalations,
					openGitFn: func(dir string) daemonGit { gitPaths = append(gitPaths, dir); return origin }},
				openRecoveryBeads: func([]string) beads.Client { return db },
				seatUsage:         seatUsageHook{list: func(string, string) ([]string, error) { return nil, nil }},
			}
			rec := session.SandboxRecord{Session: "gt-sandbox", Rig: "gastown", Polecat: "toast", Branch: tc.recBranch}
			if got := h.submittedSeatEnd(rec, "gt-hook", func(string, session.SandboxRecord) error { return nil }); got != "" {
				t.Errorf("submittedSeatEnd = %q, want the sandbox removed", got)
			}
			if !slices.Equal(origin.deletes, tc.wantDeletes) {
				t.Errorf("deletes = %v, want %v", origin.deletes, tc.wantDeletes)
			}
			if n := len(escalations.Escalations()); n != tc.wantEscalations {
				t.Errorf("escalations = %d, want %d", n, tc.wantEscalations)
			}
			if len(origin.mergeBases) != tc.wantMergeBases {
				t.Errorf("MergeBase calls = %v, want %d", origin.mergeBases, tc.wantMergeBases)
			}
			for _, base := range origin.mergeBases {
				if base != "origin/main" {
					t.Errorf("MergeBase first argument = %q, want origin/main", base)
				}
			}
			var wantPaths []string
			if tc.wantGitRepo {
				wantPaths = []string{constants.RigBareRepoPath(filepath.Join(town, "gastown"))}
			}
			if !slices.Equal(gitPaths, wantPaths) {
				t.Errorf("git repositories opened = %v, want %v", gitPaths, wantPaths)
			}
			if tc.wantLog != "" && !strings.Contains(logs.String(), tc.wantLog) {
				t.Errorf("log %q does not name %q", logs.String(), tc.wantLog)
			}
		})
	}
}

// TestDeleteMovedOffBranchWaitsForRestart: a start in flight for the seat, a kill recorded during it, or an unreadable intent record keeps the branch and logs; a finished start or a refused restart deletes it.
func TestDeleteMovedOffBranchWaitsForRestart(t *testing.T) {
	t.Parallel()
	const oldBranch, newBranch, rejected = "polecat/toast/gt-hook+x1", "polecat/toast/gt-hook+x2", "1111111"
	now := time.Date(2026, time.December, 24, 10, 0, 0, 0, time.UTC)
	const inFlight = `"starting":["2026-12-24T09:55:00Z"]`
	both := land.FormatRejectionNote(land.RejectionNote{Attempt: 1, Reason: "om requested changes", Branch: oldBranch, Target: "main", Head: rejected}) +
		"\n" + land.FormatReadyNote(land.Work{Branch: newBranch, Head: "3333333", Target: "main", Worker: "toast"})
	for _, tc := range []struct {
		name, record, wantLog string
		wantDeletes           []string
	}{
		{name: "start in flight: nothing deleted, logged", record: `{` + inFlight + `}`, wantLog: "a restart of its seat is in flight"},
		{name: "kill during a start: nothing deleted, logged", record: `{` + inFlight + `,"last_action":{"verb":"kill","outcome":"done"}}`, wantLog: "a restart of its seat is in flight"},
		{name: "unreadable record: nothing deleted, logged", record: `{`, wantLog: "cannot read its intent record"},
		{name: "finished start: deleted", record: `{"last_action":{"verb":"restart","outcome":"done"}}`, wantLog: "deleted origin/" + oldBranch, wantDeletes: []string{oldBranch + "@" + rejected}},
		{name: "refused restart: deleted", record: `{"last_action":{"verb":"restart","outcome":"refused"}}`, wantLog: "deleted origin/" + oldBranch, wantDeletes: []string{oldBranch + "@" + rejected}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			origin := &movedOffGit{pushStubGit: &pushStubGit{originRefs: []git.RemoteRef{{Name: "refs/heads/" + oldBranch, Hash: rejected}}}}
			var logs bytes.Buffer
			h := &patrolScanHost{d: &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(&logs, "", 0), clock: clockwork.NewFakeClockAt(now), openGitFn: func(string) daemonGit { return origin }}}
			path := supervisor.IntentSeat(h.seat("gastown", "toast")).Path(h.town())
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			require.NoError(t, os.WriteFile(path, []byte(tc.record), 0o600))
			h.deleteMovedOffBranch(session.SandboxRecord{Rig: "gastown", Polecat: "toast", Branch: oldBranch}, "gt-hook", both)
			if !slices.Equal(origin.deletes, tc.wantDeletes) || !strings.Contains(logs.String(), tc.wantLog) {
				t.Errorf("deletes = %v, log %q: want deletes %v, and a line naming %q", origin.deletes, logs.String(), tc.wantDeletes, tc.wantLog)
			}
		})
	}
}
