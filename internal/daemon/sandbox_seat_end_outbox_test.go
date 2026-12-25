package daemon

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/notify"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/sandbox"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/stretchr/testify/require"
)

// A seat's outbox is copied out of its sandbox before either delete step of the
// seat end can remove that sandbox: the copy is the host's only copy of what
// the seat wrote (gt-c6tofd).
func TestNoBeadAccessSeatEndCopiesTheOutboxBeforeTheDelete(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	sessionName := f.host.sessionName(endRig, endPolecat)
	if err := session.WriteSandboxRecord(f.town, session.SandboxRecord{
		Session: sessionName, Rig: endRig, Polecat: endPolecat, Gateway: "k8s",
		Branch: f.seatFields.Branch,
	}); err != nil {
		t.Fatal(err)
	}
	f.host.sandboxExists = func(string, string) (bool, error) { return true, nil }
	f.host.sandboxEndedMarker = func(string, string) (bool, error) { return true, nil }
	var order []string
	f.host.sandboxOutboxCopy = func(_ string, rec session.SandboxRecord) error {
		order = append(order, "copy")
		if rec.Session != sessionName || rec.Rig != endRig || rec.Polecat != endPolecat || rec.Gateway != "k8s" {
			t.Errorf("outbox copied from %+v, want the seat's sandbox record", rec)
		}
		return nil
	}
	f.host.sandboxDeleter = func(_ string, rec session.SandboxRecord) error {
		order = append(order, "delete")
		return nil
	}

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if !f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end did not finish a seat whose outbox was copied out")
	}
	if want := []string{"copy", "delete"}; len(order) != 2 || order[0] != want[0] || order[1] != want[1] {
		t.Fatalf("seat-end steps = %v, want %v", order, want)
	}
}

// A seat whose outbox cannot be copied out keeps its sandbox: the sandbox is
// the only copy of what the seat wrote, so nothing is deleted and the reason
// names the copy failure (gt-c6tofd).
func TestNoBeadAccessSeatEndFailedCopyOutKeepsTheSeat(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	dirs := f.seatDirs()
	sessionName := f.host.sessionName(endRig, endPolecat)
	if err := session.WriteSandboxRecord(f.town, session.SandboxRecord{
		Session: sessionName, Rig: endRig, Polecat: endPolecat, Gateway: "k8s",
		Branch: f.seatFields.Branch,
	}); err != nil {
		t.Fatal(err)
	}
	f.host.sandboxExists = func(string, string) (bool, error) { return true, nil }
	f.host.sandboxEndedMarker = func(string, string) (bool, error) { return true, nil }
	deleted := 0
	f.host.sandboxDeleter = func(string, session.SandboxRecord) error {
		deleted++
		return nil
	}
	f.host.sandboxOutboxCopy = func(string, session.SandboxRecord) error {
		return errors.New("connection reset")
	}
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end removed a seat whose outbox it could not copy out")
	}
	if deleted != 0 {
		t.Errorf("the sandbox was deleted %d times, want it kept", deleted)
	}
	if !dirExists(t, dirs.PolecatDir) {
		t.Error("the seat directory was removed, want it kept")
	}
	want := outboxNotCopiedReason + ": connection reset"
	if !strings.Contains(logs.String(), "kept: "+want) {
		t.Errorf("log %q does not name the copy failure %q", logs.String(), want)
	}
	path, err := keptSandboxSeatPath(f.town, endRig, endPolecat)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := readKeptSandboxSeatRecord(path)
	if err != nil {
		t.Fatalf("reading the kept record: %v", err)
	}
	if kept.Reason != want {
		t.Errorf("kept record reason = %q, want %q", kept.Reason, want)
	}
}

// A seat that wrote no outbox ends as it did before the copy-out existed: the
// copy is asked, finds nothing, and the seat's directories go.
func TestNoBeadAccessSeatEndWithoutAnOutboxRemovesTheSeat(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.seedSandboxBranch()
	f.retire(intent.DesiredStop)
	dirs := f.seatDirs()
	// The sandbox is still there and errored, so this end deletes it: the copy
	// runs and finds nothing.
	f.host.sandboxExists = func(string, string) (bool, error) { return true, nil }
	f.host.sandboxStatus = func(_, name string) (sandbox.Status, error) {
		return sandbox.Status{Name: name, Phase: "Error"}, nil
	}
	asked := 0
	f.host.sandboxOutboxCopy = func(string, session.SandboxRecord) error {
		asked++
		return nil // a sandbox with no outbox files: nothing to copy, no failure
	}

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if !f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end did not finish a seat that wrote no outbox")
	}
	if asked != 1 {
		t.Errorf("outbox copy asked %d times, want once", asked)
	}
	if dirExists(t, dirs.PolecatDir) {
		t.Error("the seat directory survived the end")
	}
}

// A gateway that already confirmed the sandbox gone has no outbox to read, so
// the copy is not asked, even for a seat with no record.
func TestNoBeadAccessSeatEndSkipsTheCopyWhenTheSandboxIsGone(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.seedSandboxBranch()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	f.host.sandboxOutboxCopy = func(string, session.SandboxRecord) error {
		t.Error("the outbox was copied from a sandbox the gateway said is gone")
		return nil
	}

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if !f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end did not finish a seat whose sandbox is gone")
	}
}

// A sandbox record the host cannot read keeps the seat at the copy step: the
// copy is not asked, the kept reason names the read failure, and no sandbox is
// deleted on a record this step could not read (gt-c6tofd, gt-p0nzjw).
func TestNoBeadAccessSeatEndUnreadableRecordIsNotCopied(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	sessionName := f.host.sessionName(endRig, endPolecat)
	registry := session.SandboxRegistryDir(f.town)
	if err := os.MkdirAll(registry, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registry, sessionName+".json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.host.sandboxExists = func(string, string) (bool, error) { return true, nil }
	asked := 0
	f.host.sandboxOutboxCopy = func(string, session.SandboxRecord) error {
		asked++
		return nil
	}
	deleted := 0
	f.host.sandboxDeleter = func(string, session.SandboxRecord) error {
		deleted++
		return nil
	}
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end finished a seat whose sandbox record it could not read")
	}
	if asked != 0 {
		t.Errorf("the outbox was copied %d times from a record the host could not read, want no copy", asked)
	}
	if deleted != 0 {
		t.Errorf("the sandbox was deleted %d times on a record the host could not read, want it kept", deleted)
	}
	if !strings.Contains(logs.String(), "cannot read its sandbox record") {
		t.Errorf("log %q does not name the record it could not read", logs.String())
	}
	// The seat is kept on the read failure before the end writes a kept record:
	// the log line above is the reason, and nothing was copied or deleted.
}

// A record the copy step cannot read keeps the seat there: no copy is made, no
// deleter runs, and the reason names the record. A seat with no record at all is
// still copied from the gateway-built record (gt-p0nzjw).
func TestCopySeatOutboxKeepsTheSeatWhenItsRecordCannotBeRead(t *testing.T) {
	t.Parallel()
	t.Run("unparseable record keeps the seat", func(t *testing.T) {
		t.Parallel()
		r := newRecordReap(t, recordReapOpts{gateway: "gw1"})
		registry := session.SandboxRegistryDir(r.town)
		if err := os.WriteFile(filepath.Join(registry, recordReapSession+".json"), []byte("{not json"), 0o644); err != nil {
			t.Fatal(err)
		}

		reason := r.host.copySeatOutbox("gastown", "capable", "gw1")
		if !strings.Contains(reason, "its sandbox record cannot be read, so its outbox is not copied out") {
			t.Errorf("reason = %q, want the record read failure as the keep reason", reason)
		}
		if !strings.Contains(reason, recordReapSession) {
			t.Errorf("reason = %q, want it to name the record %q", reason, recordReapSession)
		}
		if len(r.order) != 0 {
			t.Errorf("steps = %v, want no copy and no delete for a record it could not read", r.order)
		}
	})
	t.Run("absent record copies from the gateway", func(t *testing.T) {
		t.Parallel()
		r := newRecordReap(t, recordReapOpts{gateway: "gw1"})
		if err := os.Remove(filepath.Join(session.SandboxRegistryDir(r.town), recordReapSession+".json")); err != nil {
			t.Fatal(err)
		}

		if reason := r.host.copySeatOutbox("gastown", "capable", "gw1"); reason != "" {
			t.Fatalf("reason = %q, want the outbox copied with no keep reason", reason)
		}
		want := session.SandboxRecord{Session: r.host.sessionName("gastown", "capable"), Rig: "gastown", Polecat: "capable", Gateway: "gw1"}
		if len(r.copied) != 1 || r.copied[0] != want {
			t.Errorf("outbox copied from %+v, want the gateway-built record %+v", r.copied, want)
		}
	})
}

// beforeHasSessionTmux is a sessionTmux that runs before each HasSession: the
// seat end's first tmux question, which endHeldSandboxAtLanding asks after the
// copy step.
type beforeHasSessionTmux struct {
	sessionTmux
	before func()
}

func (t beforeHasSessionTmux) HasSession(name string) (bool, error) {
	t.before()
	return t.sessionTmux.HasSession(name)
}

// A sandbox record that the copy step cannot read, and that reads again before
// the delete step asks for it, must not delete the sandbox: the first call keeps
// the seat before any delete, and a later call copies the outbox before it
// deletes (gt-p0nzjw).
func TestCopySeatOutboxKeepsTheSeatWhenTheRecordReturnsBeforeTheDelete(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	dirs := f.seatDirs()
	sessionName := f.host.sessionName(endRig, endPolecat)
	record := session.SandboxRecord{Session: sessionName, Rig: endRig, Polecat: endPolecat, Gateway: "k8s", Branch: f.seatFields.Branch}
	if err := session.WriteSandboxRecord(f.town, record); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(session.SandboxRegistryDir(f.town), sessionName+".json")
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.host.sandboxExists = func(string, string) (bool, error) { return true, nil }
	f.host.sandboxEndedMarker = func(string, string) (bool, error) { return true, nil }
	var order []string
	f.host.sandboxOutboxCopy = func(string, session.SandboxRecord) error {
		order = append(order, "copy")
		return nil
	}
	f.host.sandboxDeleter = func(string, session.SandboxRecord) error {
		order = append(order, "delete")
		return nil
	}
	f.host.d.tmux = beforeHasSessionTmux{sessionTmux: f.host.d.tmux, before: func() {
		if err := session.WriteSandboxRecord(f.town, record); err != nil {
			t.Errorf("restoring the record: %v", err)
		}
	}}

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end removed a seat whose record it could not read at the copy")
	}
	if len(order) != 0 {
		t.Fatalf("seat-end steps = %v before the record was copied, want none", order)
	}
	if !dirExists(t, dirs.PolecatDir) {
		t.Error("the seat directory was removed, want it kept")
	}

	if err := session.WriteSandboxRecord(f.town, record); err != nil {
		t.Fatal(err)
	}
	if !f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end did not finish a seat whose outbox was copied out")
	}
	if want := []string{"copy", "delete"}; len(order) != 2 || order[0] != want[0] || order[1] != want[1] {
		t.Fatalf("seat-end steps = %v, want %v", order, want)
	}
}

// An errored sandbox with no record is still copied from at the seat end: the
// outbox copy runs before the branch guard reads the seat's record, so the copy
// is made from the gateway the end measured the sandbox at.
func TestNoBeadAccessSeatEndCopiesThroughItsGatewayWithoutARecord(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	f.host.sandboxExists = func(string, string) (bool, error) { return true, nil }
	var got []session.SandboxRecord
	f.host.sandboxOutboxCopy = func(_ string, rec session.SandboxRecord) error {
		got = append(got, rec)
		return nil
	}

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	f.host.endFinishedSandboxSeat(endRig, endPolecat, landed)

	if len(got) != 1 {
		t.Fatalf("outbox copied %d times, want once: %+v", len(got), got)
	}
	want := session.SandboxRecord{
		Session: f.host.sessionName(endRig, endPolecat), Rig: endRig, Polecat: endPolecat, Gateway: "gw1",
	}
	if got[0] != want {
		t.Errorf("outbox copied from %+v, want a record for the measured gateway %+v", got[0], want)
	}
}

// writeSeatOutbox writes a sandbox seat's outbox into the directory the host
// copies it to, the place the seat end reads it from. An empty argument is a
// file the seat did not write.
func writeSeatOutbox(t *testing.T, town, result, notes string) {
	t.Helper()
	dir := session.SandboxOutboxCopyDir(town, endRig, endPolecat)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, file := range []struct{ name, body string }{
		{"result.json", result},
		{"notes.md", notes},
	} {
		if file.body == "" {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, file.name), []byte(file.body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// seedSeatBead creates the bead the seat was given, so its outbox is applied to
// a bead that exists and carries the acceptance its ticks index.
func seedSeatBead(t *testing.T, f *seatEndFake, acceptance string) {
	t.Helper()
	if _, err := f.agentDB.Create(beads.CreateOptions{
		ID: endBead, Title: "the seat's task", Priority: 1, Acceptance: acceptance,
	}); err != nil {
		t.Fatal(err)
	}
}

// failingEscalationClient is the town's bead store refusing to create the
// escalation bead, every other write answering as the fake does.
type failingEscalationClient struct {
	beads.Client
	err error
}

func (c failingEscalationClient) Create(beads.CreateOptions) (*beads.Issue, error) {
	return nil, c.err
}

// failingListClient is the town's bead store refusing a listing, which is how
// the lookup for an already open escalation fails.
type failingListClient struct {
	beads.Client
	err error
}

func (c failingListClient) List(beads.ListOptions) ([]*beads.Issue, error) {
	return nil, c.err
}

// failingNotesClient is the town's bead store refusing the notes write, every
// other write answering as the fake does. A nil err stops refusing, the store
// of a later pass that answers again.
type failingNotesClient struct {
	beads.Client
	err error
}

func (c *failingNotesClient) AppendNotes(id, note string) error {
	if c.err != nil {
		return c.err
	}
	return c.Client.AppendNotes(id, note)
}

// seatOutboxEscalation is result.json carrying a HELP request, the shape a
// file-mode `gt escalate` writes: the description, then the severity line.
func seatOutboxEscalation() string {
	return `{"bead_id":"` + endBead + `","status":"done",` +
		`"escalation":{"text":"HELP: the acceptance list names a missing file\n\nSeverity: high"}}`
}

// A seat that ended with a HELP request in its outbox files it as one
// escalation bead, raised as the seat and about its bead (gt-s4gfph).
func TestNoBeadAccessSeatEndFilesTheOutboxEscalation(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.seedSandboxBranch()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	seedSeatBead(t, f, "")
	writeSeatOutbox(t, f.town, seatOutboxEscalation(), "")
	f.host.d.clock = clockwork.NewFakeClockAt(time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC))

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if !f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end did not finish a seat whose outbox it applied")
	}
	escalations, err := beads.ListEscalations(f.agentDB)
	if err != nil {
		t.Fatal(err)
	}
	if len(escalations) != 1 {
		t.Fatalf("the outbox filed %d escalation beads, want one: %+v", len(escalations), escalations)
	}
	got := escalations[0]
	if got.Title != "HELP: the acceptance list names a missing file" {
		t.Errorf("escalation title = %q, want the request's first line", got.Title)
	}
	fields := beads.ParseEscalationFields(got.Description)
	for _, c := range []struct{ what, got, want string }{
		{"severity", fields.Severity, "high"},
		{"escalated_by", fields.EscalatedBy, endRig + "/polecats/" + endPolecat},
		{"escalated_at", fields.EscalatedAt, "2026-11-16T09:00:00Z"},
		{"related_bead", fields.RelatedBead, endBead},
		{"source", fields.Source, seatEscalationSource},
	} {
		if c.got != c.want {
			t.Errorf("escalation %s = %q, want %q", c.what, c.got, c.want)
		}
	}
	if !strings.Contains(fields.Reason, "HELP: the acceptance list names a missing file") {
		t.Errorf("escalation reason = %q, want the seat's request as its detail", fields.Reason)
	}
}

// A seat whose escalation the store did not file keeps its sandbox: the
// request is what the outbox exists for, and the sandbox is where a later pass
// reads it from (gt-s4gfph).
func TestNoBeadAccessSeatEndFailedEscalationKeepsTheSeat(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	dirs := f.seatDirs()
	seedSeatBead(t, f, "## Acceptance\n\n- [ ] one\n")
	writeSeatOutbox(t, f.town, seatOutboxEscalation(), "the seat's note\n")
	f.host.openRecoveryBeads = func([]string) beads.Client {
		return failingEscalationClient{Client: f.agentDB, err: errors.New("dolt unavailable")}
	}
	removed := 0
	f.host.removeSandboxSeatDirs = func(string, string, string) (bool, error) {
		removed++
		return true, nil
	}
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end removed a seat whose escalation it could not file")
	}
	if removed != 0 {
		t.Errorf("the seat's directories were removed %d times, want the seat kept", removed)
	}
	if !dirExists(t, dirs.PolecatDir) {
		t.Error("the seat directory was removed, want it kept")
	}
	want := outboxEscalationReason + ": filing the escalation: dolt unavailable"
	if !strings.Contains(logs.String(), "kept: "+want) {
		t.Errorf("log %q does not name the unraised escalation %q", logs.String(), want)
	}
	path, err := keptSandboxSeatPath(f.town, endRig, endPolecat)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := readKeptSandboxSeatRecord(path)
	if err != nil {
		t.Fatalf("reading the kept record: %v", err)
	}
	if kept.Reason != want {
		t.Errorf("kept record reason = %q, want %q", kept.Reason, want)
	}
}

// A seat end that runs again after a failed escalation files the escalation
// alone: the notes and findings the earlier pass wrote are not written twice
// (gt-s4gfph).
func TestNoBeadAccessSeatEndRetriesOnlyTheEscalation(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.seedSandboxBranch()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	seedSeatBead(t, f, "")
	const result = `{"bead_id":"` + endBead + `","status":"done","findings":["the retry never resets its counter"],` +
		`"escalation":{"text":"HELP: nothing lands\n\nSeverity: high"}}`
	writeSeatOutbox(t, f.town, result, "the seat's note\n")
	f.host.openRecoveryBeads = func([]string) beads.Client {
		return failingEscalationClient{Client: f.agentDB, err: errors.New("dolt unavailable")}
	}
	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the first pass finished a seat whose escalation it could not file")
	}

	// The store answers again, and the patrol offers the kept seat its end.
	f.host.openRecoveryBeads = func([]string) beads.Client { return f.agentDB }
	if !f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the second pass did not finish a seat whose escalation it filed")
	}

	escalations, err := beads.ListEscalations(f.agentDB)
	if err != nil {
		t.Fatal(err)
	}
	if len(escalations) != 1 {
		t.Fatalf("the outbox filed %d escalation beads, want one: %+v", len(escalations), escalations)
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(issue.Notes, "the seat's note"); got != 1 {
		t.Errorf("the seat's note is on the bead %d times, want once: %q", got, issue.Notes)
	}
	comments, err := f.agentDB.Comments(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if len(comments) != 1 {
		t.Errorf("the bead carries %d findings, want the seat's one: %+v", len(comments), comments)
	}
}

// A seat's outbox title replaces its bead's title, the edit a file-mode
// `gt bead update` makes with no bead to write it (gt-s4gfph).
func TestNoBeadAccessSeatEndAppliesTheOutboxTitle(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.seedSandboxBranch()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	seedSeatBead(t, f, "")
	const want = "DISPROVEN: the retry resets; the counter is reset at the call site"
	writeSeatOutbox(t, f.town,
		`{"bead_id":"`+endBead+`","status":"done","title":"`+want+`"}`, "")

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if !f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end did not finish a seat whose outbox it applied")
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if issue.Title != want {
		t.Errorf("bead title = %q, want the seat's title %q", issue.Title, want)
	}
}

// An outbox is applied once however many times the seat end runs: a pass that
// reads the same bytes again writes no second note, finding, tick or escalation
// (gt-s4gfph).
func TestNoBeadAccessSeatEndAppliesAnOutboxOnce(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.seedSandboxBranch()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	seedSeatBead(t, f, "## Acceptance\n\n- [ ] the fix holds\n")
	const result = `{"bead_id":"` + endBead + `","status":"done","ticked_boxes":[0],` +
		`"findings":["the retry never resets its counter"],` +
		`"escalation":{"text":"HELP: nothing lands\n\nSeverity: high"}}`
	writeSeatOutbox(t, f.town, result, "the seat's note\n")

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if !f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end did not finish a seat whose outbox it applied")
	}
	if !f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the second pass did not finish the same seat")
	}

	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(issue.Notes, "the seat's note"); got != 1 {
		t.Errorf("the seat's note is on the bead %d times, want once: %q", got, issue.Notes)
	}
	if !strings.Contains(issue.AcceptanceCriteria, "- [x] the fix holds") {
		t.Errorf("acceptance = %q, want the seat's ticked box", issue.AcceptanceCriteria)
	}
	comments, err := f.agentDB.Comments(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if len(comments) != 1 {
		t.Errorf("the bead carries %d findings, want the seat's one: %+v", len(comments), comments)
	}
	escalations, err := beads.ListEscalations(f.agentDB)
	if err != nil {
		t.Fatal(err)
	}
	if len(escalations) != 1 {
		t.Fatalf("two passes filed %d escalation beads, want one: %+v", len(escalations), escalations)
	}
}

// A second raise of one bead's request adds no escalation bead: one open
// escalation stands for the request, however many passes read the outbox
// (gt-s4gfph).
func TestNoBeadAccessSeatEndDoesNotFileTheEscalationTwice(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.seedSandboxBranch()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	seedSeatBead(t, f, "")
	writeSeatOutbox(t, f.town, seatOutboxEscalation(), "")

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if !f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end did not finish a seat whose outbox it applied")
	}
	// A record the host lost is the case the escalation's own key answers: the
	// next pass reads the same outbox as unapplied.
	path, err := appliedSeatOutboxPath(f.town, endRig, endPolecat)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if !f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the second pass did not finish the same seat")
	}
	escalations, err := beads.ListEscalations(f.agentDB)
	if err != nil {
		t.Fatal(err)
	}
	if len(escalations) != 1 {
		t.Fatalf("two passes filed %d escalation beads, want one: %+v", len(escalations), escalations)
	}
}

// A seat-end raise skips a request the poll already raised and closed, still files a different one, and fails on an unreadable record (gt-3jt9j3).
func TestNoBeadAccessSeatEndEscalateSkipsWhatThePollRaised(t *testing.T) {
	t.Parallel()
	const text = "HELP: nothing lands\n\nSeverity: high"
	raised := `{"filed":[],"raised":["` + notify.FingerprintLabel(seatEscalationKey(endBead, text)) + `"]}`
	tests := []struct {
		name, record, text string
		want               int
		wantErr            bool
	}{
		{"a key the poll raised, its escalation closed", raised, text, 1, false},
		{"a key for a different text", raised, "HELP: something else\n\nSeverity: high", 2, false},
		{"a record that does not parse", "not the file's shape\n", text, 1, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			outboxPollWriteFiled(t, f.town, tc.record)
			esc, err := beads.CreateEscalationBead(f.agentDB, "HELP: nothing lands", &beads.EscalationFields{Reason: text, Fingerprint: notify.FingerprintLabel(seatEscalationKey(endBead, text))})
			if err == nil {
				err = f.agentDB.Close(esc.ID)
			}
			if err != nil {
				t.Fatalf("preparing the poll's closed escalation: %v", err)
			}
			err = f.host.seatEndEscalate(endBead, "furiosa", tc.text)
			if (err != nil) != tc.wantErr {
				t.Errorf("seatEndEscalate error = %v, want error %v", err, tc.wantErr)
			}
			if got := len(outboxPollEscalations(t, f.agentDB)); got != tc.want {
				t.Errorf("seatEndEscalate left %d escalation beads, want %d", got, tc.want)
			}
		})
	}
}

// A first pass files no escalation the outbox poll already raised, and keeps
// the seat when the poll's raised record cannot be read (gt-4bg3oc).
func TestNoBeadAccessSeatEndSkipsAnEscalationThePollRaised(t *testing.T) {
	t.Parallel()
	const text = "HELP: the acceptance list names a missing file\n\nSeverity: high"
	raised := `{"filed":[],"raised":["` + notify.FingerprintLabel(seatEscalationKey(endBead, text)) + `"]}`
	tests := []struct {
		name, record string
		wantKept     bool
	}{
		{"the request the poll raised", raised, false},
		{"a raised record that does not parse", "not the file's shape\n", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			f.seedAgent()
			f.retire(intent.DesiredStop)
			seedSeatBead(t, f, "")
			writeSeatOutbox(t, f.town, seatOutboxEscalation(), "")
			outboxPollWriteFiled(t, f.town, tc.record)
			esc, err := beads.CreateEscalationBead(f.agentDB, "HELP: the acceptance list names a missing file", &beads.EscalationFields{Reason: text, Fingerprint: notify.FingerprintLabel(seatEscalationKey(endBead, text))})
			if err == nil {
				err = f.agentDB.Close(esc.ID)
			}
			if err != nil {
				t.Fatalf("preparing the poll's closed escalation: %v", err)
			}
			reason := f.host.applySeatOutbox(endRig, endPolecat, endBead)
			if kept := reason != ""; kept != tc.wantKept {
				t.Fatalf("applySeatOutbox kept the seat for %q, want kept %v", reason, tc.wantKept)
			}
			if tc.wantKept && !strings.HasPrefix(reason, outboxEscalationReason) {
				t.Errorf("kept reason = %q, want %q", reason, outboxEscalationReason)
			}
			if got := len(outboxPollEscalations(t, f.agentDB)); got != 1 {
				t.Errorf("the first pass left %d escalation beads, want the poll's one alone", got)
			}
		})
	}
}

// A retry skips an escalation the poll raised, files one it did not, and keeps the seat on an unparsable record (gt-myploy).
func TestNoBeadAccessSeatEndRetrySkipsAnEscalationThePollRaised(t *testing.T) {
	t.Parallel()
	const text = "HELP: the acceptance list names a missing file\n\nSeverity: high"
	key := notify.FingerprintLabel(seatEscalationKey(endBead, text))
	tests := []struct {
		name, record string
		want         int // escalation beads after the retry, the poll's closed one included
		wantKept     bool
	}{
		{"the request the poll raised", `{"filed":[],"raised":["` + key + `"]}`, 1, false},
		{"no key the poll raised", `{"filed":[],"raised":[]}`, 2, false},
		{"a raised record that does not parse", "not the file's shape\n", 1, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			f.seedAgent()
			f.retire(intent.DesiredStop)
			seedSeatBead(t, f, "")
			writeSeatOutbox(t, f.town, seatOutboxEscalation(), "")
			outboxPollWriteFiled(t, f.town, tc.record)
			// The poll's escalation for the request, already closed.
			esc, err := beads.CreateEscalationBead(f.agentDB, "HELP: the acceptance list names a missing file", &beads.EscalationFields{Reason: text, Fingerprint: key})
			if err == nil {
				err = f.agentDB.Close(esc.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			f.host.recordAppliedSeatOutbox(endRig, endPolecat, appliedSeatOutbox{Bead: endBead, Digest: seatOutboxDigest([]byte(seatOutboxEscalation()), nil)})
			reason := f.host.applySeatOutbox(endRig, endPolecat, endBead)
			if got := len(outboxPollEscalations(t, f.agentDB)); got != tc.want || strings.HasPrefix(reason, outboxEscalationReason) != tc.wantKept {
				t.Errorf("the retry left %d escalation beads and reason %q, want %d beads and kept %v", got, reason, tc.want, tc.wantKept)
			}
			if applied, _, err := readAppliedSeatOutbox(f.town, endRig, endPolecat); err != nil || applied.Escalated == tc.wantKept {
				t.Errorf("the applied record is %+v (err %v), want escalated %v", applied, err, !tc.wantKept)
			}
		})
	}
}

// A seat that wrote notes but no result.json is reported: the notes are not
// applied, since nothing names the outcome they belong to, and the copy keeps
// them (gt-s4gfph).
func TestNoBeadAccessSeatEndNotesWithoutAResultAreReported(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.seedSandboxBranch()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	seedSeatBead(t, f, "")
	writeSeatOutbox(t, f.town, "", "the seat's note\n")
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if !f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end kept a seat whose outbox holds no result.json")
	}
	if !strings.Contains(logs.String(), "holds notes.md but no result.json") {
		t.Errorf("log %q does not report the notes it applied nothing from", logs.String())
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if issue.Notes != "" {
		t.Errorf("notes = %q, want the bead untouched", issue.Notes)
	}
}

// A name a path cannot hold names no applied record: the write and the read
// both refuse it rather than reaching outside the runtime directory
// (gt-s4gfph).
func TestNoBeadAccessSeatEndRefusesAnUnnameableAppliedRecord(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if _, err := appliedSeatOutboxPath(town, endRig, "../escape"); err == nil {
		t.Error("a polecat name that leaves the runtime directory named an applied record")
	}
	if _, _, err := readAppliedSeatOutbox(town, endRig, "../escape"); err == nil {
		t.Error("a polecat name that leaves the runtime directory read an applied record")
	}
}

// An applied record the host cannot read applies the outbox again, and says so:
// a repeated note is the lesser harm, a record taken as applied is not
// (gt-s4gfph).
func TestNoBeadAccessSeatEndReappliesAnUnreadableAppliedRecord(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		write func(t *testing.T, path string)
	}{
		{
			name: "a record that is not JSON",
			write: func(t *testing.T, path string) {
				if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "a directory where the record should be",
			write: func(t *testing.T, path string) {
				if err := os.MkdirAll(path, 0o755); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			f.seedAgent()
			f.seedSandboxBranch()
			f.retire(intent.DesiredStop)
			f.seatDirs()
			seedSeatBead(t, f, "")
			writeSeatOutbox(t, f.town, seatOutboxEscalation(), "the seat's note\n")
			landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
			if !f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
				t.Fatal("the first pass did not finish the seat")
			}
			path, err := appliedSeatOutboxPath(f.town, endRig, endPolecat)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			tt.write(t, path)
			var logs strings.Builder
			f.host.d.logger = log.New(&logs, "", 0)

			if !f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
				t.Fatal("the second pass did not finish the seat")
			}
			if !strings.Contains(logs.String(), "its applied record cannot be read, so its outbox is applied again") {
				t.Errorf("log %q does not report the record it could not read", logs.String())
			}
			issue, err := f.agentDB.Show(endBead)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(issue.Notes, "the seat's note"); got != 2 {
				t.Errorf("the seat's note is on the bead %d times, want the outbox applied again: %q", got, issue.Notes)
			}
		})
	}
}

// An escalation the store cannot search for keeps the seat: the request may
// already be filed, and a keep is the answer to a question that did not answer
// (gt-s4gfph).
func TestNoBeadAccessSeatEndUnreadableEscalationLookupKeepsTheSeat(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	dirs := f.seatDirs()
	seedSeatBead(t, f, "")
	writeSeatOutbox(t, f.town, seatOutboxEscalation(), "")
	f.host.openRecoveryBeads = func([]string) beads.Client {
		return failingListClient{Client: f.agentDB, err: errors.New("dolt unavailable")}
	}

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end finished a seat whose escalation lookup it could not read")
	}
	if !dirExists(t, dirs.PolecatDir) {
		t.Error("the seat directory was removed, want it kept")
	}
	path, err := keptSandboxSeatPath(f.town, endRig, endPolecat)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := readKeptSandboxSeatRecord(path)
	if err != nil {
		t.Fatalf("reading the kept record: %v", err)
	}
	if !strings.HasPrefix(kept.Reason, outboxEscalationReason) {
		t.Errorf("kept record reason = %q, want %q", kept.Reason, outboxEscalationReason)
	}
}

// A seat the town has re-slung works another bead, and its sandbox, outbox and
// intent record belong to that run. The landed bead's end leaves the outbox
// alone: it neither copies nor applies it, so another run's result is never
// read as the landed bead's, not even to be refused, and the seat is kept
// (gt-wipy7q).
func TestNoBeadAccessSeatEndLeavesAMovedOnSeatsOutbox(t *testing.T) {
	t.Parallel()
	const movedBead = "gt-moved"
	f := newSeatEndFake(t)
	f.seatFields.Branch = "polecat/" + endPolecat + "/" + movedBead + "+mxc1mezl"
	f.seedAgent()
	f.seedSandboxBranch()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	seedSeatBead(t, f, "")
	writeSeatOutbox(t, f.town, `{"bead_id":"`+movedBead+`","status":"done",`+
		`"escalation":{"text":"HELP: the other run needs a hand\n\nSeverity: high"}}`, "")
	copies := 0
	f.host.sandboxOutboxCopy = func(string, session.SandboxRecord) error {
		copies++
		return nil
	}
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end removed a seat that works another bead than the landed one")
	}
	if copies != 0 {
		t.Errorf("its outbox was copied out %d times, want it left for the run it belongs to", copies)
	}
	if strings.Contains(logs.String(), "its outbox is not applied") {
		t.Errorf("the end read another run's outbox as the landed bead's:\n%s", logs.String())
	}
	path, err := appliedSeatOutboxPath(f.town, endRig, endPolecat)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("its outbox left an applied record, want nothing applied (stat: %v)", err)
	}
	escalations, err := beads.ListEscalations(f.agentDB)
	if err != nil {
		t.Fatal(err)
	}
	if len(escalations) != 0 {
		t.Errorf("the moved-on outbox filed %d escalation beads, want none", len(escalations))
	}
}

// seedRecordlessMovedOnSeat is a seat with no sandbox record whose intent record
// names movedBead. Its outbox names the landed bead, so an end that reads it applies it.
func seedRecordlessMovedOnSeat(t *testing.T, movedBead string) (*seatEndFake, *strings.Builder) {
	t.Helper()
	f := newSeatEndFake(t)
	f.seatFields.Branch = ""
	f.seedAgent()
	f.retire(intent.DesiredStop)
	seedRecordWorkBead(t, f.town, movedBead)
	f.seatDirs()
	seedSeatBead(t, f, "")
	writeSeatOutbox(t, f.town, `{"bead_id":"`+endBead+`","status":"done",`+
		`"escalation":{"text":"HELP: the seat needs a hand\n\nSeverity: high"}}`, "")
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	return f, &logs
}

// A seat with no sandbox record whose intent record names another bead works
// that bead, so the landed bead's end writes nothing from its outbox (gt-2jk2py).
func TestNoBeadAccessSeatEndLeavesRecordlessMovedOnSeatsOutbox(t *testing.T) {
	t.Parallel()
	f, _ := seedRecordlessMovedOnSeat(t, "gt-moved")
	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end removed a seat that works another bead than the landed one")
	}
	path, err := appliedSeatOutboxPath(f.town, endRig, endPolecat)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the end applied the outbox to the landed bead, want it left for the run it belongs to (stat: %v)", err)
	}
	escalations, err := beads.ListEscalations(f.agentDB)
	if err != nil {
		t.Fatal(err)
	}
	if len(escalations) != 0 {
		t.Errorf("the end filed %d escalation beads from another run's outbox, want none", len(escalations))
	}
}

// The end of a recordless seat that works another bead says its outbox is left
// for that run, and never that the outbox is not applied (gt-2jk2py).
func TestNoBeadAccessSeatEndLogsRecordlessMovedOnOutboxLeft(t *testing.T) {
	t.Parallel()
	f, logs := seedRecordlessMovedOnSeat(t, "gt-moved")
	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	f.host.endFinishedSandboxSeat(endRig, endPolecat, landed)
	if !strings.Contains(logs.String(), "its outbox is left for that run") {
		t.Errorf("the end did not say its outbox is left for that run:\n%s", logs.String())
	}
	if strings.Contains(logs.String(), "its outbox is not applied") {
		t.Errorf("the end read another run's outbox as the landed bead's:\n%s", logs.String())
	}
}

// An outbox the validator refuses is reported and not applied, and it does not
// keep the seat: the sandbox holds the same bytes, so a later pass would refuse
// them the same way, and the copy stays on the host for an operator
// (gt-s4gfph).
func TestNoBeadAccessSeatEndRefusedOutboxIsNotApplied(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.seedSandboxBranch()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	seedSeatBead(t, f, "")
	writeSeatOutbox(t, f.town, `{"bead_id":"gt-someone-else","status":"done"}`, "")
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if !f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end kept a seat whose outbox belongs to another bead")
	}
	if !strings.Contains(logs.String(), "its outbox is not applied") {
		t.Errorf("log %q does not report the refused outbox", logs.String())
	}
	escalations, err := beads.ListEscalations(f.agentDB)
	if err != nil {
		t.Fatal(err)
	}
	if len(escalations) != 0 {
		t.Errorf("the refused outbox filed %d escalation beads, want none", len(escalations))
	}
}

// An outbox the host cannot read keeps the seat: nothing is applied from a read
// that failed, and the sandbox stays with the copy (gt-s4gfph).
func TestNoBeadAccessSeatEndUnreadableOutboxKeepsTheSeat(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	dirs := f.seatDirs()
	seedSeatBead(t, f, "")
	// result.json is a directory, so the read fails in a way that is not
	// "the seat wrote none".
	dir := session.SandboxOutboxCopyDir(f.town, endRig, endPolecat)
	if err := os.MkdirAll(filepath.Join(dir, "result.json"), 0o755); err != nil {
		t.Fatal(err)
	}

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end removed a seat whose outbox it could not read")
	}
	if !dirExists(t, dirs.PolecatDir) {
		t.Error("the seat directory was removed, want it kept")
	}
	path, err := keptSandboxSeatPath(f.town, endRig, endPolecat)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := readKeptSandboxSeatRecord(path)
	if err != nil {
		t.Fatalf("reading the kept record: %v", err)
	}
	if !strings.HasPrefix(kept.Reason, outboxNotReadReason) {
		t.Errorf("kept record reason = %q, want %q", kept.Reason, outboxNotReadReason)
	}
}

// A second, different HELP request about the same bead is a second ask: the
// first request's open escalation does not stand for it, so it files its own
// bead rather than being dropped as a repeat (gt-kj60e4).
func TestNoBeadAccessSeatEndFilesASecondDistinctRequest(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	seedSeatBead(t, f, "")
	const first = `{"bead_id":"` + endBead + `","status":"done",` +
		`"escalation":{"text":"HELP: the retry loop never ends\n\nSeverity: high"}}`
	const second = `{"bead_id":"` + endBead + `","status":"done",` +
		`"escalation":{"text":"HELP: the acceptance list names a missing file\n\nSeverity: high"}}`

	writeSeatOutbox(t, f.town, first, "")
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
		t.Fatalf("the first request kept the seat: %s", reason)
	}
	writeSeatOutbox(t, f.town, second, "")
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
		t.Fatalf("the second request kept the seat: %s", reason)
	}

	escalations, err := beads.ListEscalations(f.agentDB)
	if err != nil {
		t.Fatal(err)
	}
	if len(escalations) != 2 {
		t.Fatalf("two requests about one bead filed %d escalation beads, want one each: %+v", len(escalations), escalations)
	}
	titles := make(map[string]bool, len(escalations))
	for _, escalation := range escalations {
		titles[escalation.Title] = true
	}
	for _, want := range []string{
		"HELP: the retry loop never ends",
		"HELP: the acceptance list names a missing file",
	} {
		if !titles[want] {
			t.Errorf("escalation titles = %v, want %q among them", titles, want)
		}
	}
}

// A first line longer than seatEscalationTitleMax is shortened to a title bd
// accepts, while the whole request stays the reason and names the fingerprint
// (gt-xpcgzb); TestNoBeadAccessSeatEndFilesTheOutboxEscalation holds a short one.
func TestNoBeadAccessSeatEndShortensALongEscalationTitle(t *testing.T) {
	t.Parallel()
	// The expected titles are whole runes, so a cut inside one would differ.
	tests := []struct{ name, line, want string }{
		{"a 940-byte line ends at its first sentence", strings.Repeat("a", 150) + ". " + strings.Repeat("b", 788), strings.Repeat("a", 150) + "."},
		{"a multi-byte line is cut on a rune boundary", strings.Repeat("日", 100), strings.Repeat("日", 65) + "…"},
		{"a sentence ending past the limit is cut short", strings.Repeat("a", 210) + ". " + strings.Repeat("b", 30), strings.Repeat("a", 197) + "…"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			require.NoError(t, f.host.fileSeatEscalation(endBead, "furiosa", tc.line))
			escalations, err := beads.ListEscalations(f.agentDB)
			require.NoError(t, err)
			require.Len(t, escalations, 1)
			require.Equal(t, tc.want, escalations[0].Title)
			require.LessOrEqual(t, len(escalations[0].Title), seatEscalationTitleMax)
			fields := beads.ParseEscalationFields(escalations[0].Description)
			require.Equal(t, tc.line, fields.Reason)
			require.Equal(t, notify.FingerprintLabel(seatEscalationKey(endBead, tc.line)), fields.Fingerprint)
		})
	}
}

// A note its store refused keeps the seat: the bead does not carry what the seat
// wrote, and the copy the end read is the host's only remaining one (gt-kj60e4).
func TestNoBeadAccessSeatEndFailedNoteWriteKeepsTheSeat(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	dirs := f.seatDirs()
	seedSeatBead(t, f, "")
	writeSeatOutbox(t, f.town, `{"bead_id":"`+endBead+`","status":"done"}`, "the seat's note\n")
	f.host.openRecoveryBeads = func([]string) beads.Client {
		return &failingNotesClient{Client: f.agentDB, err: errors.New("dolt unavailable")}
	}
	removed := 0
	f.host.removeSandboxSeatDirs = func(string, string, string) (bool, error) {
		removed++
		return true, nil
	}
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end removed a seat whose note its store refused")
	}
	if removed != 0 {
		t.Errorf("the seat's directories were removed %d times, want the seat kept", removed)
	}
	if !dirExists(t, dirs.PolecatDir) {
		t.Error("the seat directory was removed, want it kept")
	}
	want := outboxApplyReason + ": outbox: append notes to " + endBead + ": dolt unavailable"
	if !strings.Contains(logs.String(), "kept: "+want) {
		t.Errorf("log %q does not name the refused note %q", logs.String(), want)
	}
	path, err := keptSandboxSeatPath(f.town, endRig, endPolecat)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := readKeptSandboxSeatRecord(path)
	if err != nil {
		t.Fatalf("reading the kept record: %v", err)
	}
	if kept.Reason != want {
		t.Errorf("kept record reason = %q, want %q", kept.Reason, want)
	}
}

// slungSeatEnd is a seat slung on endBead with no turn end and an outbox holding result (gt-uds0gt).
func slungSeatEnd(t *testing.T, result string) *seatEndFake {
	t.Helper()
	f := newSeatEndFake(t)
	writeJSONFile(t, intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: endPolecat}.Path(f.town), &intent.Record{Agent: endSandboxIn, SlungBead: endBead, SlungAt: time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC)})
	f.seatDirs()
	seedSeatBead(t, f, "")
	writeSeatOutbox(t, f.town, result, "")
	return f
}

// A seat end records the ESCALATED stop of a slung seat whose outbox asks for help above LOW (gt-uds0gt).
func TestNoBeadAccessSeatEndRecordsEscalationStop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, result, state, exit string }{
		{"medium escalation", `{"bead_id":"` + endBead + `","status":"done","escalation":{"text":"HELP: a missing file\n\nSeverity: medium"}}`, string(beads.AgentStateStuck), done.ExitEscalated},
		{"low escalation", `{"bead_id":"` + endBead + `","status":"done","escalation":{"text":"HELP: a missing file\n\nSeverity: low"}}`, "", ""},
		{"no escalation", `{"bead_id":"` + endBead + `","status":"done"}`, "", ""},
		{"submission", endedSeatSubmission(), "", ""},
	} {
		f := slungSeatEnd(t, tc.result)
		f.host.endFinishedSandboxSeat(endRig, endPolecat, sandboxSeatLanding{BeadID: endBead, Branch: endBranch})
		rec, err := intent.Read(f.town, intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: endPolecat})
		if err != nil || rec.TurnState != tc.state || rec.ExitType != tc.exit {
			t.Errorf("%s: record %+v, %v; want turn state %q, exit %q", tc.name, rec, err, tc.state, tc.exit)
		}
	}
}

// A stop the record cannot take is logged with its seat, and the escalation is still filed (gt-uds0gt).
func TestNoBeadAccessSeatEndStopWriteFails(t *testing.T) {
	t.Parallel()
	f := slungSeatEnd(t, seatOutboxEscalation())
	// A file where the record's lock directory goes: the record still reads, its write fails.
	writeJSONFile(t, filepath.Join(f.town, ".runtime", "locks", "intent", endRig), "not a directory")
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	f.host.endFinishedSandboxSeat(endRig, endPolecat, sandboxSeatLanding{BeadID: endBead, Branch: endBranch})
	if got, err := beads.ListEscalations(f.agentDB); err != nil || len(got) != 1 {
		t.Errorf("escalation beads = %d, %v; want the one the outbox filed", len(got), err)
	}
	if want := "sandbox seat end " + endRig + "/" + endPolecat + ": the seat's stop"; !strings.Contains(logs.String(), want) {
		t.Errorf("log %q does not name the seat's stop, want %q", logs.String(), want)
	}
}

// A seat kept for a refused write is offered again, and the retry writes the
// note the bead never got without repeating the finding the first pass wrote
// (gt-kj60e4).
func TestNoBeadAccessSeatEndRetriesOnlyTheRefusedWrite(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.seedSandboxBranch()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	seedSeatBead(t, f, "")
	const result = `{"bead_id":"` + endBead + `","status":"done",` +
		`"findings":["the retry never resets its counter"]}`
	writeSeatOutbox(t, f.town, result, "the seat's note\n")
	f.host.d.logger = log.New(io.Discard, "", 0)
	refusing := &failingNotesClient{Client: f.agentDB, err: errors.New("dolt unavailable")}
	f.host.openRecoveryBeads = func([]string) beads.Client { return refusing }

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the first pass finished a seat whose note its store refused")
	}

	// The store answers again, and the patrol offers the kept seat its end.
	refusing.err = nil
	if !f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the second pass did not finish a seat whose note it wrote")
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(issue.Notes, "the seat's note"); got != 1 {
		t.Errorf("the seat's note is on the bead %d times, want the one the retry wrote: %q", got, issue.Notes)
	}
	comments, err := f.agentDB.Comments(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if len(comments) != 1 {
		t.Errorf("the bead carries %d findings, want the seat's one: %+v", len(comments), comments)
	}
}

// A seat recorded ESCALATED on its bead keeps the bead open and files the escalation (gt-qxlclw).
func TestNoBeadAccessSeatEndEscalatedBeadStaysHooked(t *testing.T) {
	t.Parallel()
	f := slungSeatEnd(t, `{"bead_id":"`+endBead+`","status":"deferred","escalation":{"text":"HELP: a missing file\n\nSeverity: high"}}`)
	f.host.endFinishedSandboxSeat(endRig, endPolecat, sandboxSeatLanding{BeadID: endBead, Branch: endBranch})
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if issue.Status != string(beads.StatusOpen) {
		t.Errorf("bead status = %q, want %q", issue.Status, beads.StatusOpen)
	}
	if got, err := beads.ListEscalations(f.agentDB); err != nil || len(got) != 1 {
		t.Errorf("escalation beads = %d, %v; want the one the outbox filed", len(got), err)
	}
}

// The poll reads a request the seat end filed and closed: no second escalation,
// and the poll records the seat's stop for it (gt-b9xyqw).
func TestNoBeadAccessOutboxPollSkipsWhatTheSeatEndRaised(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	seat := intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: endPolecat}
	seedIntentRecord(t, f.town, seat, func(r *intent.Record) {
		r.SlungBead = endBead
		r.SlungAt = time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC)
	})
	if err := f.host.seatEndEscalate(endBead, endRig+"/polecats/"+endPolecat, "HELP: the acceptance list names a missing file\n\nSeverity: high"); err != nil {
		t.Fatal(err)
	}
	open, err := beads.ListEscalations(f.agentDB)
	if err != nil || len(open) != 1 {
		t.Fatalf("the seat end left %d open escalations, %v; want one", len(open), err)
	}
	if err := f.agentDB.Close(open[0].ID); err != nil {
		t.Fatal(err)
	}
	req := outboxPollRequest{Rig: endRig, Polecat: endPolecat, Bead: endBead, Result: []byte(seatOutboxEscalation())}
	if err := outboxPollTestFiling(t, f.town, f.agentDB, io.Discard)(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if got := outboxPollEscalations(t, f.agentDB); len(got) != 1 {
		t.Errorf("the seat end and the poll filed %d escalation beads for one request, want one: %+v", len(got), got)
	}
	rec, err := intent.Read(f.town, seat)
	if err != nil {
		t.Fatal(err)
	}
	if rec.ExitType != done.ExitEscalated {
		t.Errorf("the seat's exit type = %q, want %q: the poll records the stop of a closed request it skipped", rec.ExitType, done.ExitEscalated)
	}
}

// With the seat end's escalation still open, the poll files no second one (gt-b9xyqw).
func TestNoBeadAccessOutboxPollSkipsAnOpenSeatEndEscalation(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	if err := f.host.seatEndEscalate(endBead, endRig+"/polecats/"+endPolecat, "HELP: the acceptance list names a missing file\n\nSeverity: high"); err != nil {
		t.Fatal(err)
	}
	req := outboxPollRequest{Rig: endRig, Polecat: endPolecat, Bead: endBead, Result: []byte(seatOutboxEscalation())}
	if err := outboxPollTestFiling(t, f.town, f.agentDB, io.Discard)(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if got := outboxPollEscalations(t, f.agentDB); len(got) != 1 {
		t.Errorf("the seat end and the poll filed %d escalation beads for one open request, want one: %+v", len(got), got)
	}
}

// An unreadable raised record does not block the poll's filing: it is logged,
// and the escalation is filed through the open-escalation check (gt-b9xyqw).
func TestNoBeadAccessOutboxPollFilesThroughAnUnreadableRaisedRecord(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	outboxPollWriteFiled(t, f.town, "not the poll's record\n")
	var logs strings.Builder
	req := outboxPollRequest{Rig: endRig, Polecat: endPolecat, Bead: endBead, Result: []byte(seatOutboxEscalation())}
	if err := outboxPollTestFiling(t, f.town, f.agentDB, &logs)(context.Background(), req); err != nil {
		t.Fatalf("the poll kept a request it could file: %v", err)
	}
	if got, err := beads.ListEscalations(f.agentDB); err != nil || len(got) != 1 {
		t.Errorf("escalation beads = %d, %v; want the one the poll filed", len(got), err)
	}
	if !strings.Contains(logs.String(), "the raised record cannot be read") {
		t.Errorf("log %q does not name the raised record it could not read", logs.String())
	}
}

// A raised record the seat end cannot write is logged, and the request stays filed (gt-b9xyqw).
func TestNoBeadAccessSeatEndRaisedRecordWriteFails(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	// A dangling symlink where the record's directory goes: the record reads as absent, and no write reaches it.
	if err := os.MkdirAll(constants.TownRuntimePath(f.town), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), filepath.Dir(outboxPollFiledPath(f.town))); err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	if err := f.host.seatEndEscalate(endBead, endRig+"/polecats/"+endPolecat, "HELP: the acceptance list names a missing file\n\nSeverity: high"); err != nil {
		t.Fatalf("the seat end kept a request it filed: %v", err)
	}
	if got, err := beads.ListEscalations(f.agentDB); err != nil || len(got) != 1 {
		t.Errorf("escalation beads = %d, %v; want the one the seat end filed", len(got), err)
	}
	if !strings.Contains(logs.String(), "could not be recorded as raised") {
		t.Errorf("log %q does not name the raised record that was not written", logs.String())
	}
}

// A bead stays deferred unless its seat's record reads ESCALATED for it, and an
// unreadable record is logged with its seat (gt-qxlclw).
func TestNoBeadAccessSeatEndStillDefers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		record     any // a JSON string is no record, so it reads as unreadable
		unreadable bool
	}{
		{"another exit", intent.Record{SlungBead: endBead, TurnState: string(beads.AgentStateStuck), ExitType: done.ExitDeferred, LastWorkBead: endBead}, false},
		{"another bead", intent.Record{SlungBead: endBead, TurnState: string(beads.AgentStateStuck), ExitType: done.ExitEscalated, LastWorkBead: "gt-other"}, false},
		{"unreadable record", "not a record", true},
	} {
		f := slungSeatEnd(t, `{"bead_id":"`+endBead+`","status":"deferred","escalation":{"text":"HELP: a missing file\n\nSeverity: high"}}`)
		writeJSONFile(t, intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: endPolecat}.Path(f.town), tc.record)
		var logs strings.Builder
		f.host.d.logger = log.New(&logs, "", 0)
		f.host.applySeatOutbox(endRig, endPolecat, endBead)
		issue, err := f.agentDB.Show(endBead)
		if err != nil {
			t.Fatal(err)
		}
		if issue.Status != string(beads.StatusDeferred) {
			t.Errorf("%s: bead status = %q, want %q", tc.name, issue.Status, beads.StatusDeferred)
		}
		if tc.unreadable && !strings.Contains(logs.String(), "sandbox seat end "+endRig+"/"+endPolecat+": its intent record cannot be read") {
			t.Errorf("%s: log %q does not name the seat and its unreadable record", tc.name, logs.String())
		}
	}
}

// refusedStatusClient refuses the first status write and answers the later ones:
// the store of a pass whose deferred status the bead never got.
type refusedStatusClient struct {
	beads.Client
	refused bool
}

func (c *refusedStatusClient) Update(id string, opts beads.UpdateOptions) error {
	if opts.Status != nil && !c.refused {
		c.refused = true
		return errors.New("dolt unavailable")
	}
	return c.Client.Update(id, opts)
}

// A deferred outbox applied to a bead waiting to land writes no status and keeps
// its notes (gt-1tljzf).
func TestNoBeadAccessSeatEndLeavesAReadyBeadsStatus(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	seedSeatBead(t, f, "")
	if err := f.agentDB.Update(endBead, beads.UpdateOptions{AddLabels: []string{land.LabelReadyToLand}}); err != nil {
		t.Fatal(err)
	}
	writeSeatOutbox(t, f.town, `{"bead_id":"`+endBead+`","status":"deferred"}`, "the seat's note\n")
	f.host.d.logger = log.New(io.Discard, "", 0)
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
		t.Fatalf("the seat end kept a seat whose outbox applied: %s", reason)
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if issue.Status == string(beads.StatusDeferred) || !strings.Contains(issue.Notes, "the seat's note") {
		t.Errorf("bead status = %q, notes = %q: want the bead not deferred, with the seat's note", issue.Status, issue.Notes)
	}
}

// A deferred status the store refused is retried once the bead waits to land: the
// retry writes no status and leaves nothing pending (gt-1tljzf).
func TestNoBeadAccessSeatEndRetryLeavesAReadyBeadsStatus(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	seedSeatBead(t, f, "")
	writeSeatOutbox(t, f.town, `{"bead_id":"`+endBead+`","status":"deferred"}`, "the seat's note\n")
	f.host.d.logger = log.New(io.Discard, "", 0)
	refused := &refusedStatusClient{Client: f.agentDB}
	f.host.openRecoveryBeads = func([]string) beads.Client { return refused }
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); !strings.HasPrefix(reason, outboxApplyReason) {
		t.Fatalf("first pass reason = %q, want it kept for %q", reason, outboxApplyReason)
	}
	if err := f.agentDB.Update(endBead, beads.UpdateOptions{AddLabels: []string{land.LabelReadyToLand}}); err != nil {
		t.Fatal(err)
	}
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
		t.Fatalf("retry pass kept the seat: %s", reason)
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	applied, haveApplied, err := readAppliedSeatOutbox(f.town, endRig, endPolecat)
	if issue.Status == string(beads.StatusDeferred) || err != nil || !haveApplied || len(applied.Pending) != 0 {
		t.Errorf("bead status = %q, applied record %+v (%v, read %v): want the bead not deferred and nothing pending", issue.Status, applied, haveApplied, err)
	}
}

// A submission applied to a seat slung for its bead marks the seat submitted, so
// ClearLanded stops it. A record slung for another bead is not changed, and an
// unreadable record is logged without keeping the seat (gt-fu5zg7).
func TestNoBeadAccessSeatEndMarksTheSeatSubmitted(t *testing.T) {
	t.Parallel()
	seat := intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: endPolecat}
	for _, tc := range []struct {
		name      string
		slungBead string
		broken    bool
	}{
		{"slung for the bead", endBead, false},
		{"slung for another bead", "gt-other", false},
		{"unreadable record", endBead, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			if tc.broken {
				f.brokenRecord()
			} else {
				writeJSONFile(t, seat.Path(f.town), &intent.Record{Agent: endSandboxIn, SlungBead: tc.slungBead, SlungAt: testEpoch})
			}
			f.seatDirs()
			seedSeatBead(t, f, "")
			writeSeatOutbox(t, f.town, seatOutboxSubmission(), "")
			var logs strings.Builder
			f.host.d.logger = log.New(&logs, "", 0)
			if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
				t.Fatalf("the seat end kept a seat whose submission applied: %s", reason)
			}
			if tc.broken {
				if !strings.Contains(logs.String(), "its submission of "+endBead+" is not marked submitted") {
					t.Errorf("log %q does not name the submission that was not marked", logs.String())
				}
				return
			}
			rec, err := intent.Read(f.town, seat)
			if err != nil {
				t.Fatal(err)
			}
			if tc.slungBead != endBead {
				if rec.Submitted() || rec.WorkBead != "" {
					t.Errorf("record = %+v, want the one slung for %s not changed", rec, tc.slungBead)
				}
				return
			}
			if !rec.Submitted() || rec.WorkBead != endBead {
				t.Fatalf("record = %+v, want submitted for %s", rec, endBead)
			}
			if changed, err := intent.ClearLanded(f.town, seat, endBead, "landing worker", testEpoch); err != nil || !changed {
				t.Errorf("ClearLanded changed = %v, err = %v, want the submitted seat stopped", changed, err)
			}
		})
	}
}

// refusedSeatFake is a seat that was slung endBead and wrote result, with endBead
// closed when closed is set, so a submission for it is refused.
func refusedSeatFake(t *testing.T, closed bool, result string) *seatEndFake {
	t.Helper()
	return refusedSeatFakeAccepting(t, closed, "", result)
}

// refusedSeatFakeAccepting is refusedSeatFake for a bead whose acceptance text is acceptance.
func refusedSeatFakeAccepting(t *testing.T, closed bool, acceptance, result string) *seatEndFake {
	t.Helper()
	f := newSeatEndFake(t)
	seedSeatBead(t, f, acceptance)
	if closed {
		require.NoError(t, f.agentDB.Close(endBead))
	}
	writeSeatOutbox(t, f.town, result, "")
	_, err := intent.Update(f.town, intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: endPolecat}, func(r *intent.Record) error {
		r.Agent, r.Desired = endSandboxIn, intent.DesiredStop
		r.SlungBead, r.SlungAt = endBead, testEpoch
		return nil
	})
	require.NoError(t, err)
	return f
}

// A submission the host refuses on a closed bead records the seat's turn end for
// its bead, as a landing does (an open bead records the escalation stop instead:
// TestApplySeatOutboxRefusedOpenBead); an accepted submission and a HELP stop
// record none here, and a failed write is logged while the apply keeps its result. A pass after a failed
// write records the turn end again, and a pass over an applied outbox whose bead
// cannot be read keeps its result (gt-spa805).
func TestApplySeatOutboxRefusedSubmission(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name            string
		closed          bool
		result          string
		endErr          error
		wantCalls       int
		wantEscalations int
		wantLog         string
	}{
		{"a submission for a closed bead records its turn end once", true, seatOutboxSubmission(), nil, 1, 1, ""},
		{"an accepted submission records none here", false, seatOutboxSubmission(), nil, 0, 0, ""},
		{"an outbox with no submission records none", false, seatOutboxEscalation(), nil, 0, 1, ""},
		{"a failed write is logged and the apply keeps its result", true, seatOutboxSubmission(), errors.New("not writable"), 1, 1,
			"the turn end of its refused submission is not recorded: not writable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := refusedSeatFake(t, tt.closed, tt.result)
			var calls []string
			f.host.landedTurnEnd = func(_ string, _ intent.Seat, beadID string, _ time.Time) error {
				calls = append(calls, beadID)
				return tt.endErr
			}
			var logs strings.Builder
			f.host.d.logger = log.New(&logs, "", 0)
			require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead), "the apply keeps its usual result")
			require.Len(t, calls, tt.wantCalls)
			if tt.wantCalls > 0 {
				require.Equal(t, endBead, calls[0])
			}
			escalations, err := beads.ListEscalations(f.agentDB)
			require.NoError(t, err)
			require.Len(t, escalations, tt.wantEscalations)
			if tt.wantLog != "" {
				require.Contains(t, logs.String(), tt.wantLog)
			}
		})
	}
	t.Run("a pass after a failed write records the turn end again", func(t *testing.T) {
		t.Parallel()
		f := refusedSeatFake(t, true, seatOutboxSubmission())
		f.host.d.logger = log.New(io.Discard, "", 0)
		f.host.landedTurnEnd = func(string, intent.Seat, string, time.Time) error { return errors.New("not writable") }
		require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead))
		writes := 0
		f.host.landedTurnEnd = func(town string, seat intent.Seat, beadID string, at time.Time) error {
			writes++ // the record is writable on the next pass
			return recordLandedTurnEnd(town, seat, beadID, at)
		}
		require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead))
		require.Equal(t, 1, writes, "the pass that finds the outbox applied records the turn end once")
		rec, err := intent.Read(f.town, intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: endPolecat})
		require.NoError(t, err)
		require.Equal(t, string(beads.AgentStateDone), rec.TurnState, "the pass that finds the outbox applied records the turn end")
	})
	t.Run("an applied outbox whose bead cannot be read keeps the pass's result", func(t *testing.T) {
		t.Parallel()
		f := refusedSeatFake(t, true, seatOutboxSubmission())
		f.host.d.logger = log.New(io.Discard, "", 0)
		f.host.landedTurnEnd = func(string, intent.Seat, string, time.Time) error { return errors.New("not writable") }
		require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead), "the first pass applies the outbox whole")
		writes := 0
		f.host.landedTurnEnd = func(string, intent.Seat, string, time.Time) error { writes++; return nil }
		var logs strings.Builder
		f.host.d.logger = log.New(&logs, "", 0)
		f.host.openRecoveryBeads = func([]string) beads.Client {
			return failingShowClient{Client: f.agentDB, err: errors.New("dolt unavailable")}
		}
		require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead), "a failed bead read keeps the whole-apply result")
		require.Equal(t, 0, writes, "the refusal cannot be judged without its bead, so no turn end is recorded")
		require.Equal(t, 1, strings.Count(logs.String(), "\n"), "log = %q, want one line", logs.String())
		require.Contains(t, logs.String(), "cannot be read")
	})
}

// A submission refused on an open bead leaves the seat hooked: its record gets the
// escalation stop (TurnState stuck, ExitType ESCALATED), not a done turn, so the
// sandbox is kept while the escalation is open. A HELP stop's record is not
// overwritten, a bead that cannot be read records nothing, and a closed bead keeps
// its done turn end (gt-hl294y).
func TestApplySeatOutboxRefusedOpenBead(t *testing.T) {
	t.Parallel()
	const unticked = "- [ ] the seat's box"
	seat := intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: endPolecat}
	t.Run("a refusal on an open bead records the escalation stop, not a done turn", func(t *testing.T) {
		t.Parallel()
		f := refusedSeatFakeAccepting(t, false, unticked, seatOutboxSubmission())
		f.host.d.logger = log.New(io.Discard, "", 0)
		ends := 0
		f.host.landedTurnEnd = func(string, intent.Seat, string, time.Time) error { ends++; return nil }
		require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead), "the apply keeps its usual result")
		require.Zero(t, ends, "an open bead's refusal records no done turn")
		rec, err := intent.Read(f.town, seat)
		require.NoError(t, err)
		require.Equal(t, done.DoneTurnState(done.ExitEscalated), rec.TurnState)
		require.Equal(t, done.ExitEscalated, rec.ExitType)
		require.Equal(t, endBead, rec.LastWorkBead)
	})
	t.Run("a HELP stop's ESCALATED record is not overwritten by a refusal", func(t *testing.T) {
		t.Parallel()
		f := refusedSeatFakeAccepting(t, false, unticked, seatOutboxSubmission())
		f.host.d.logger = log.New(io.Discard, "", 0)
		_, err := intent.Update(f.town, seat, func(r *intent.Record) error {
			r.TurnState, r.ExitType, r.LastWorkBead = done.DoneTurnState(done.ExitEscalated), done.ExitEscalated, endBead
			return nil
		})
		require.NoError(t, err)
		ends := 0
		f.host.landedTurnEnd = func(string, intent.Seat, string, time.Time) error { ends++; return nil }
		require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead), "the apply keeps its usual result")
		require.Zero(t, ends, "a refusal over a stop writes no turn end")
		rec, err := intent.Read(f.town, seat)
		require.NoError(t, err)
		require.Equal(t, done.DoneTurnState(done.ExitEscalated), rec.TurnState)
		require.Equal(t, done.ExitEscalated, rec.ExitType)
	})
	t.Run("a refusal on a closed bead records the done turn end", func(t *testing.T) {
		t.Parallel()
		f := refusedSeatFake(t, true, seatOutboxSubmission())
		f.host.d.logger = log.New(io.Discard, "", 0)
		require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead), "the apply keeps its usual result")
		rec, err := intent.Read(f.town, seat)
		require.NoError(t, err)
		require.Equal(t, string(beads.AgentStateDone), rec.TurnState)
	})
	t.Run("a bead that cannot be read records no turn end and logs it", func(t *testing.T) {
		t.Parallel()
		f := refusedSeatFake(t, false, seatOutboxSubmission())
		var logs strings.Builder
		f.host.d.logger = log.New(&logs, "", 0)
		f.host.openRecoveryBeads = func([]string) beads.Client {
			return failingShowClient{Client: f.agentDB, err: errors.New("dolt unavailable")}
		}
		ends := 0
		f.host.landedTurnEnd = func(string, intent.Seat, string, time.Time) error { ends++; return nil }
		require.Error(t, f.host.recordRefusedSeatTurn(endRig, endPolecat, endBead))
		require.Zero(t, ends, "an unreadable bead records no done turn")
		rec, err := intent.Read(f.town, seat)
		require.NoError(t, err)
		require.Empty(t, rec.TurnState, "an unreadable bead records no turn state")
		require.Contains(t, logs.String(), "cannot read its bead: dolt unavailable")
	})
}

// showCount counts the bead reads a pass makes, through the store it wraps.
type showCount struct {
	beads.Client
	n *int
}

func (c showCount) Show(id string) (*beads.Issue, error) { *c.n++; return c.Client.Show(id) }

// originReadCount counts the origin reads a pass makes, through the git seam it wraps.
type originReadCount struct {
	daemonGit
	n *int
}

func (g originReadCount) ListRemoteRefsWithHashes(remote, prefix string) ([]git.RemoteRef, error) {
	*g.n++
	return g.daemonGit.ListRemoteRefsWithHashes(remote, prefix)
}

// A refused submission applied whole is judged by the first pass that finds it
// applied: that pass reads the bead and origin, records the turn end and sets
// RefusalJudged, so later passes read nothing. A judgment that fails leaves the
// flag unset for the next pass (gt-4bevqu).
func TestApplySeatOutboxRefusalJudgedOnce(t *testing.T) {
	t.Parallel()
	judged := func(t *testing.T, f *seatEndFake) bool {
		t.Helper()
		rec, _, err := readAppliedSeatOutbox(f.town, endRig, endPolecat)
		require.NoError(t, err)
		return rec.RefusalJudged
	}
	t.Run("a pass after the judging one reads no bead or origin and records no turn end", func(t *testing.T) {
		t.Parallel()
		f := refusedSeatFake(t, true, seatOutboxSubmission())
		f.host.d.logger = log.New(io.Discard, "", 0)
		ends := 0
		f.host.landedTurnEnd = func(string, intent.Seat, string, time.Time) error { ends++; return nil }
		require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead)) // the first pass
		require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead)) // the judging pass
		require.True(t, judged(t, f))
		shows, reads := 0, 0
		f.host.openRecoveryBeads = func([]string) beads.Client { return showCount{Client: f.agentDB, n: &shows} }
		f.host.d.openGitFn = func(string) daemonGit { return originReadCount{daemonGit: f.origin, n: &reads} }
		require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead))
		require.Zero(t, shows, "a judged outbox reads no bead")
		require.Zero(t, reads, "a judged outbox reads no origin")
		require.Equal(t, 2, ends, "the first pass and the judging pass each record a turn end")
	})
	t.Run("a failed bead read leaves the flag unset for the next pass", func(t *testing.T) {
		t.Parallel()
		f := refusedSeatFake(t, true, seatOutboxSubmission())
		f.host.d.logger = log.New(io.Discard, "", 0)
		ends := 0
		f.host.landedTurnEnd = func(string, intent.Seat, string, time.Time) error { ends++; return nil }
		require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead))
		f.host.openRecoveryBeads = func([]string) beads.Client {
			return failingShowClient{Client: f.agentDB, err: errors.New("dolt unavailable")}
		}
		require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead))
		require.False(t, judged(t, f))
		f.host.openRecoveryBeads = func([]string) beads.Client { return f.agentDB }
		require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead))
		require.True(t, judged(t, f))
		require.Equal(t, 2, ends, "the failed read records no turn end, the next pass records one")
	})
	t.Run("a failed origin read leaves the flag unset for the next pass", func(t *testing.T) {
		t.Parallel()
		f := refusedSeatFake(t, true, seatOutboxSubmission())
		f.host.d.logger = log.New(io.Discard, "", 0)
		ends := 0
		f.host.landedTurnEnd = func(string, intent.Seat, string, time.Time) error { ends++; return nil }
		require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead))
		f.origin.originErr = errors.New("origin unreachable")
		require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead))
		require.False(t, judged(t, f))
		f.origin.originErr = nil
		require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead))
		require.True(t, judged(t, f))
		require.Equal(t, 2, ends, "the failed read records no turn end, the next pass records one")
	})
	t.Run("a failed turn-end write leaves the flag unset for the next pass", func(t *testing.T) {
		t.Parallel()
		f := refusedSeatFake(t, true, seatOutboxSubmission())
		f.host.d.logger = log.New(io.Discard, "", 0)
		writes := 0
		f.host.landedTurnEnd = func(string, intent.Seat, string, time.Time) error { writes++; return nil }
		require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead))
		f.host.landedTurnEnd = func(string, intent.Seat, string, time.Time) error { writes++; return errors.New("not writable") }
		require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead))
		require.False(t, judged(t, f))
		f.host.landedTurnEnd = func(string, intent.Seat, string, time.Time) error { writes++; return nil }
		require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead))
		require.True(t, judged(t, f))
		require.Equal(t, 3, writes, "the next pass records the turn end once, after the failed write")
	})
	t.Run("an applied outbox with no submission never judges and writes no flag", func(t *testing.T) {
		t.Parallel()
		f := refusedSeatFake(t, false, seatOutboxEscalation())
		f.host.d.logger = log.New(io.Discard, "", 0)
		ends := 0
		f.host.landedTurnEnd = func(string, intent.Seat, string, time.Time) error { ends++; return nil }
		require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead))
		shows := 0
		f.host.openRecoveryBeads = func([]string) beads.Client { return showCount{Client: f.agentDB, n: &shows} }
		require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead))
		require.Zero(t, shows)
		require.Zero(t, ends)
		require.False(t, judged(t, f))
	})
}

// needsSplitRefusingClient refuses the needs-split label update while refuse is set.
type needsSplitRefusingClient struct {
	beads.Client
	refuse bool
}

func (c *needsSplitRefusingClient) Update(id string, opts beads.UpdateOptions) error {
	if c.refuse && len(opts.AddLabels) == 1 && opts.AddLabels[0] == polecat.NeedsSplitLabel {
		return errors.New("dolt unavailable")
	}
	return c.Client.Update(id, opts)
}

// A needs_split result labels and comments the bead then releases it; a failed label write keeps both pending.
func TestNoBeadAccessSeatEndNeedsSplit(t *testing.T) {
	t.Parallel()
	const seat = endRig + "/polecats/" + endPolecat
	const reason = "two packages"
	names := []string{"labels, comments and releases", "failed label write releases nothing and keeps both pending"}
	for i, name := range names {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fail := i == 1
			f := slungSeatEnd(t, `{"bead_id":"`+endBead+`","status":"deferred","needs_split":"`+reason+`"}`)
			setHolder(t, f, seat)
			client := &needsSplitRefusingClient{Client: f.agentDB, refuse: fail}
			f.host.openRecoveryBeads = func([]string) beads.Client { return client }
			kept := f.host.applySeatOutbox(endRig, endPolecat, endBead)
			if fail {
				require.True(t, strings.HasPrefix(kept, outboxApplyReason), "first pass reason = %q, want %q", kept, outboxApplyReason)
				rec, _, err := readAppliedSeatOutbox(f.town, endRig, endPolecat)
				require.NoError(t, err)
				require.Equal(t, []string{seatOutboxSplitWrite, seatOutboxStatusWrite}, rec.Pending)
				issue, err := f.agentDB.Show(endBead)
				require.NoError(t, err)
				require.True(t, issue.Assignee == seat && !beads.HasLabel(issue, polecat.NeedsSplitLabel), "failed label write: assignee %q labels %v, want %q kept and no %s", issue.Assignee, issue.Labels, seat, polecat.NeedsSplitLabel)
				client.refuse = false
				kept = f.host.applySeatOutbox(endRig, endPolecat, endBead)
			}
			require.Empty(t, kept, "seat end kept its outbox: %s", kept)
			issue, err := f.agentDB.Show(endBead)
			require.NoError(t, err)
			require.True(t, issue.Status == string(beads.StatusOpen) && issue.Assignee == "" && beads.HasLabel(issue, polecat.NeedsSplitLabel), "status %q assignee %q labels %v, want open, unassigned and %s", issue.Status, issue.Assignee, issue.Labels, polecat.NeedsSplitLabel)
			comments, err := f.agentDB.Comments(endBead)
			require.NoError(t, err)
			require.True(t, len(comments) == 1 && comments[0].Author == seat && comments[0].Text == reason, "comments = %+v, want one from %s with %q", comments, seat, reason)
		})
	}
}

// failingWriteClient refuses the write named by fail while refuse is set: the resume_branch note or the seat's comment.
type failingWriteClient struct {
	beads.Client
	fail   string
	refuse bool
}

func (c *failingWriteClient) AppendNotes(id, note string) error {
	if c.refuse && c.fail == "note" && strings.HasPrefix(note, patrolscan.ResumeBranchKey) {
		return errors.New("dolt unavailable")
	}
	return c.Client.AppendNotes(id, note)
}

func (c *failingWriteClient) AddCommentAs(id, author, text string) error {
	if c.refuse && c.fail == "comment" {
		return errors.New("dolt unavailable")
	}
	return c.Client.AddCommentAs(id, author, text)
}

// A needs-split result WriteNeedsSplitResult built labels the bead needs-split and rework, comments the reason and records the branch once as the resume_branch note; a failed write keeps the split pending, and the retry records the note and the comment once each.
func TestNoBeadAccessSeatEndNeedsSplitRecordsResumeBranch(t *testing.T) {
	t.Parallel()
	const seat = endRig + "/polecats/" + endPolecat
	const refusal, sha = "two packages", "0123abc"
	var result []byte
	read := func() ([]byte, error) { return nil, os.ErrNotExist }
	write := func(b []byte) error { result = b; return nil }
	require.NoError(t, done.WriteNeedsSplitResult(read, write, endBead, refusal, endBranch, sha))
	reason := refusal + "\n\nbranch " + endBranch + " at " + sha
	for name, fail := range map[string]string{"labels, comments and records the branch": "", "failed note write keeps the split pending": "note", "failed comment write keeps the split pending": "comment"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := slungSeatEnd(t, string(result))
			setHolder(t, f, seat)
			client := &failingWriteClient{Client: f.agentDB, fail: fail, refuse: fail != ""}
			f.host.openRecoveryBeads = func([]string) beads.Client { return client }
			kept := f.host.applySeatOutbox(endRig, endPolecat, endBead)
			if fail != "" {
				require.True(t, strings.HasPrefix(kept, outboxApplyReason), "first pass reason = %q, want %q", kept, outboxApplyReason)
				rec, _, err := readAppliedSeatOutbox(f.town, endRig, endPolecat)
				require.NoError(t, err)
				require.Equal(t, []string{seatOutboxSplitWrite, seatOutboxStatusWrite}, rec.Pending)
				client.refuse = false
				kept = f.host.applySeatOutbox(endRig, endPolecat, endBead)
			}
			require.Empty(t, kept, "seat end kept its outbox: %s", kept)
			issue, err := f.agentDB.Show(endBead)
			require.NoError(t, err)
			require.True(t, beads.HasLabel(issue, polecat.NeedsSplitLabel) && beads.HasLabel(issue, polecat.ReworkLabel), "labels %v, want %s and %s", issue.Labels, polecat.NeedsSplitLabel, polecat.ReworkLabel)
			require.Equal(t, endBranch, patrolscan.ResumeBranchFromNotes(issue.Notes), "notes = %q, want the resume branch", issue.Notes)
			require.Equal(t, 1, strings.Count(issue.Notes, patrolscan.ResumeBranchKey), "notes = %q, want one %s line", issue.Notes, patrolscan.ResumeBranchKey)
			comments, err := f.agentDB.Comments(endBead)
			require.NoError(t, err)
			require.True(t, len(comments) == 1 && comments[0].Author == seat && comments[0].Text == reason, "comments = %+v, want one from %s with %q", comments, seat, reason)
		})
	}
}

// A needs-split reason with no branch tail labels and comments the bead but adds no rework label and no resume_branch note, and logs that no branch was named.
func TestNoBeadAccessSeatEndNeedsSplitWithoutBranch(t *testing.T) {
	t.Parallel()
	const seat = endRig + "/polecats/" + endPolecat
	f := slungSeatEnd(t, `{"bead_id":"`+endBead+`","status":"deferred","needs_split":"two packages"}`)
	setHolder(t, f, seat)
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	f.host.openRecoveryBeads = func([]string) beads.Client { return f.agentDB }
	require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead))
	issue, err := f.agentDB.Show(endBead)
	require.NoError(t, err)
	require.True(t, beads.HasLabel(issue, polecat.NeedsSplitLabel) && !beads.HasLabel(issue, polecat.ReworkLabel), "labels %v, want %s and no %s", issue.Labels, polecat.NeedsSplitLabel, polecat.ReworkLabel)
	require.NotContains(t, issue.Notes, patrolscan.ResumeBranchKey)
	require.Contains(t, logs.String(), "no branch named")
	require.Contains(t, logs.String(), endBead)
}

// needsSplitOutbox is the outbox result holding a needs-split reason for branch.
func needsSplitOutbox(branch string) string {
	return `{"bead_id":"` + endBead + `","status":"deferred","needs_split":"two packages\n\nbranch ` + branch + ` at 0123abc"}`
}

// TestNoBeadAccessSeatEndNeedsSplitBranchChecks: a branch of another bead or
// shape or not on origin records no resume_branch note or rework label and logs
// which; the needs-split label and comment are still written, and a failed
// origin read keeps the split pending (gt-cq2r9m).
func TestNoBeadAccessSeatEndNeedsSplitBranchChecks(t *testing.T) {
	t.Parallel()
	const seat = endRig + "/polecats/" + endPolecat
	for name, tc := range map[string]struct {
		branch, why string
		refs        []git.RemoteRef
		originErr   error
	}{
		"another bead's branch":                {"polecat/agate/gt-other+x1", "not this bead's polecat branch", []git.RemoteRef{{Name: "refs/heads/polecat/agate/gt-other+x1", Hash: endSubmittedHead}}, nil},
		"a branch of wrong shape":              {"polecat/agate/" + endBead, "not this bead's polecat branch", []git.RemoteRef{{Name: "refs/heads/polecat/agate/" + endBead, Hash: endSubmittedHead}}, nil},
		"a branch not on origin":               {endBranch, "not on origin", nil, nil},
		"a branch origin lists with no commit": {endBranch, "not on origin", []git.RemoteRef{{Name: "refs/heads/" + endBranch}}, nil},
		"a failed origin read stays pending":   {endBranch, "", nil, errors.New("ls-remote failed")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := slungSeatEnd(t, needsSplitOutbox(tc.branch))
			setHolder(t, f, seat)
			f.origin.originRefs, f.origin.originErr = tc.refs, tc.originErr
			var logs strings.Builder
			f.host.d.logger = log.New(&logs, "", 0)
			f.host.openRecoveryBeads = func([]string) beads.Client { return f.agentDB }
			kept := f.host.applySeatOutbox(endRig, endPolecat, endBead)
			issue, err := f.agentDB.Show(endBead)
			require.NoError(t, err)
			require.NotContains(t, issue.Notes, patrolscan.ResumeBranchKey)
			require.False(t, beads.HasLabel(issue, polecat.ReworkLabel), "labels %v, want no %s", issue.Labels, polecat.ReworkLabel)
			if tc.originErr != nil {
				require.True(t, strings.HasPrefix(kept, outboxApplyReason), "kept = %q, want %q", kept, outboxApplyReason)
				rec, _, err := readAppliedSeatOutbox(f.town, endRig, endPolecat)
				require.NoError(t, err)
				require.Equal(t, []string{seatOutboxSplitWrite, seatOutboxStatusWrite}, rec.Pending)
				return
			}
			require.Empty(t, kept, "seat end kept its outbox: %s", kept)
			require.True(t, beads.HasLabel(issue, polecat.NeedsSplitLabel), "labels %v, want %s", issue.Labels, polecat.NeedsSplitLabel)
			comments, err := f.agentDB.Comments(endBead)
			require.NoError(t, err)
			require.Len(t, comments, 1)
			for _, want := range []string{endBead, tc.branch, tc.why} {
				require.Contains(t, logs.String(), want)
			}
		})
	}
}

// unreadableShowClient refuses the bead read a branch's resume_branch note makes first.
type unreadableShowClient struct{ beads.Client }

func (unreadableShowClient) Show(string) (*beads.Issue, error) {
	return nil, errors.New("dolt unavailable")
}

// A needs-split write whose bead cannot be read returns its error, keeps the split label written, and records no resume_branch note; a store with no origin check wired refuses the branch and keeps the split pending.
func TestNoBeadAccessSeatEndNeedsSplitUnreadableBead(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	seedSeatBead(t, f, "")
	store := &seatOutboxStore{bd: unreadableShowClient{f.agentDB}, branchOnOrigin: func(string) (bool, error) { return true, nil }}
	require.Error(t, store.MarkNeedsSplit(endBead, "two packages\n\nbranch "+endBranch+" at 0123abc"))
	issue, err := f.agentDB.Show(endBead)
	require.NoError(t, err)
	require.True(t, beads.HasLabel(issue, polecat.NeedsSplitLabel), "labels %v, want %s", issue.Labels, polecat.NeedsSplitLabel)
	require.NotContains(t, issue.Notes, patrolscan.ResumeBranchKey)

	unwired := &seatOutboxStore{bd: f.agentDB}
	require.Error(t, unwired.MarkNeedsSplit(endBead, "two packages\n\nbranch "+endBranch+" at 0123abc"))
	require.Equal(t, []string{seatOutboxSplitWrite, seatOutboxStatusWrite}, unwired.pending)
}
