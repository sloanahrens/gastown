package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/land"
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

// endedSeatSubmission is the result.json of a done submission for endBead: a
// finding, and the branch the seat pushed for landing at the head origin holds.
func endedSeatSubmission() string {
	return `{"bead_id":"` + endBead + `","status":"done",` +
		`"findings":["the retry never resets its counter"],` +
		`"submission":{"branch":"` + endBranch + `","head":"` + endSubmittedHead + `",` +
		`"target":"main","submitted_at":"2026-11-16T18:40:48Z"}}`
}

// endedSeatOutboxCopy makes the seat's outbox copy write result and notes in
// place of the fixture's copy, and answers the ready write's origin read with
// the head the submission reports, so the block is written.
func endedSeatOutboxCopy(r *recordReap, result, notes string) {
	r.host.sandboxOutboxCopy = func(town string, rec session.SandboxRecord) error {
		dir := session.SandboxOutboxCopyDir(town, rec.Rig, rec.Polecat)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, seatOutboxResultFile), []byte(result), 0o600); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, seatOutboxNotesFile), []byte(notes), 0o600)
	}
	origin := &pushStubGit{originRefs: []git.RemoteRef{{Name: "refs/heads/" + endBranch, Hash: endSubmittedHead}}}
	r.host.d.openGitFn = func(string) daemonGit { return origin }
}

// seedEndedSeatBead creates the bead the ended seat was given, the one its
// outbox is applied to.
func seedEndedSeatBead(t *testing.T, r *recordReap) {
	t.Helper()
	if _, err := r.agents.Create(beads.CreateOptions{ID: endBead, Title: "the seat's task", Priority: 1}); err != nil {
		t.Fatal(err)
	}
}

// notesRefusingClient is the town's bead store refusing the seat's note, every
// other write answering as the fake does.
type notesRefusingClient struct {
	beads.Client
}

func (c notesRefusingClient) AppendNotes(string, string) error {
	return errors.New("dolt unavailable")
}

// An outbox whose copy is a done submission is applied to its bead: the READY TO
// LAND block and the ready label are written there, and the seat is not kept
// (gt-kas6b6).
func TestApplyEndedSeatOutboxWritesTheReadyBlock(t *testing.T) {
	t.Parallel()
	r := newRecordReap(t, recordReapOpts{gateway: "gw"})
	seedEndedSeatBead(t, r)
	endedSeatOutboxCopy(r, endedSeatSubmission(), "the seat's note\n")
	if reason := r.host.applyEndedSeatOutbox(endedSeatRecord(), endBead); reason != "" {
		t.Fatalf("applyEndedSeatOutbox reason = %q, want \"\" for an outbox it applied", reason)
	}
	issue, err := r.agents.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(issue.Notes, land.ReadyNoteMarker) {
		t.Errorf("bead notes = %q, want the seat's %s block", issue.Notes, land.ReadyNoteMarker)
	}
	if !beads.HasLabel(issue, land.LabelReadyToLand) {
		t.Errorf("bead labels = %v, want %s", issue.Labels, land.LabelReadyToLand)
	}
}

// A second pass over the same copied outbox writes nothing again: the note, the
// finding, the READY TO LAND block and the ready label each stay at one, and the
// pass returns "" (gt-kas6b6).
func TestApplyEndedSeatOutboxSecondCallWritesNothingAgain(t *testing.T) {
	t.Parallel()
	r := newRecordReap(t, recordReapOpts{gateway: "gw"})
	seedEndedSeatBead(t, r)
	endedSeatOutboxCopy(r, endedSeatSubmission(), "the seat's note\n")
	if reason := r.host.applyEndedSeatOutbox(endedSeatRecord(), endBead); reason != "" {
		t.Fatalf("first pass reason = %q, want \"\"", reason)
	}
	if reason := r.host.applyEndedSeatOutbox(endedSeatRecord(), endBead); reason != "" {
		t.Fatalf("second pass reason = %q, want \"\" for an outbox an earlier pass applied", reason)
	}
	issue, err := r.agents.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(issue.Notes, "the seat's note"); got != 1 {
		t.Errorf("the seat's note is on the bead %d times, want once: %q", got, issue.Notes)
	}
	if got := strings.Count(issue.Notes, land.ReadyNoteMarker); got != 1 {
		t.Errorf("the bead carries %d %s blocks, want one: %q", got, land.ReadyNoteMarker, issue.Notes)
	}
	labels := 0
	for _, label := range issue.Labels {
		if label == land.LabelReadyToLand {
			labels++
		}
	}
	if labels != 1 {
		t.Errorf("the bead carries %s %d times, want once: %v", land.LabelReadyToLand, labels, issue.Labels)
	}
	comments, err := r.agents.Comments(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if len(comments) != 1 {
		t.Errorf("the bead carries %d findings, want the seat's one: %+v", len(comments), comments)
	}
}

// An outbox the bead store refuses to apply is returned as the keep reason, so
// the seat waits for a pass that writes it in full (gt-kas6b6).
func TestApplyEndedSeatOutboxRefusedApplyIsTheKeepReason(t *testing.T) {
	t.Parallel()
	r := newRecordReap(t, recordReapOpts{gateway: "gw"})
	seedEndedSeatBead(t, r)
	endedSeatOutboxCopy(r, endedSeatSubmission(), "the seat's note\n")
	r.host.openRecoveryBeads = func([]string) beads.Client { return notesRefusingClient{Client: r.agents} }
	if reason := r.host.applyEndedSeatOutbox(endedSeatRecord(), endBead); !strings.HasPrefix(reason, outboxApplyReason) {
		t.Errorf("applyEndedSeatOutbox reason = %q, want it kept for %q", reason, outboxApplyReason)
	}
}
