package done

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/role"
)

// turnEndNoteAt is the clock the turn-end note is dated from.
var turnEndNoteAt = time.Date(2026, 11, 29, 7, 14, 0, 0, time.UTC)

// countingNotesAppender records the turn-end notes a run appends.
type countingNotesAppender struct{ calls int }

func (c *countingNotesAppender) AppendNotes(string, string) error {
	c.calls++
	return nil
}

// turnEndNoteRun is a polecat run with a work bead in its fake store, so a
// note appended to it can be read back.
func turnEndNoteRun(t *testing.T, issueID string) (*doneRun, *beadsfake.Fake, *[]string) {
	t.Helper()
	db := beadsfake.New(beadsfake.WithPrefix("gt"))
	db.Seed(seededAgentBead(), beads.Issue{ID: "gt-work", Title: "work", Status: "open"})
	var warned []string
	r := intentRecordRun(t, db, &warned)
	r.issueID = issueID
	r.now = func() time.Time { return turnEndNoteAt }
	return r, db, &warned
}

// A run with no state callback writes the turn's end to the work bead's notes,
// where the host reads it after the seat's sandbox town is gone.
func TestTurnEndNoteFromDoneTurnEnd(t *testing.T) {
	t.Parallel()
	r, db, warned := turnEndNoteRun(t, "gt-work")
	r.runEndAppender = db

	if err := reportDone(r, ExitCompleted); err != nil {
		t.Fatalf("reportDone: %v", err)
	}
	if len(*warned) != 0 {
		t.Errorf("a recorded turn end warned: %v", *warned)
	}

	work, err := db.Show("gt-work")
	if err != nil {
		t.Fatalf("show the work bead: %v", err)
	}
	if got := strings.Count(work.Notes, land.TurnEndMarker); got != 1 {
		t.Fatalf("work bead holds %d TURN END notes, want 1:\n%s", got, work.Notes)
	}
	note, ok := land.ParseTurnEndNote(work.Notes, "gastown/polecats/nux")
	if !ok {
		t.Fatalf("the work bead's notes carry no turn end for the seat:\n%s", work.Notes)
	}
	if note.State != DoneTurnState(ExitCompleted) || note.Exit != ExitCompleted || note.Cleanup != "clean" || !note.Ended.Equal(turnEndNoteAt) {
		t.Errorf("turn end note = %+v, want state %q, exit %q, cleanup clean, ended %v", note, DoneTurnState(ExitCompleted), ExitCompleted, turnEndNoteAt)
	}
}

// No seat to write for (crew) and no bead id to write to both leave the work
// bead's notes alone.
func TestTurnEndNoteFromDoneSkipped(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		crew    bool
		issueID string
	}{
		{name: "crew", crew: true, issueID: "gt-work"},
		{name: "empty bead id", issueID: ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r, db, warned := turnEndNoteRun(t, tt.issueID)
			if tt.crew {
				r.agent = Agent{Role: role.Crew, Rig: "gastown", Polecat: "nux"}
			}
			appender := &countingNotesAppender{}
			r.runEndAppender = appender

			if err := reportDone(r, ExitCompleted); err != nil {
				t.Fatalf("reportDone: %v", err)
			}
			if appender.calls != 0 {
				t.Errorf("AppendNotes calls = %d, want 0", appender.calls)
			}
			if len(*warned) != 0 {
				t.Errorf("a skipped turn-end note warned: %v", *warned)
			}
			work, err := db.Show("gt-work")
			if err != nil {
				t.Fatalf("show the work bead: %v", err)
			}
			if strings.Contains(work.Notes, land.TurnEndMarker) {
				t.Errorf("work bead notes = %q, want no TURN END note", work.Notes)
			}
		})
	}
}

// A failed note append warns with the bead and the consequence, and the rest
// of the run's writes still happen.
func TestTurnEndNoteFromDoneAppendFails(t *testing.T) {
	t.Parallel()
	r, db, warned := turnEndNoteRun(t, "gt-work")
	r.runEndAppender = failingNotesAppender{err: errors.New("dolt unavailable")}

	if err := reportDone(r, ExitCompleted); err != nil {
		t.Fatalf("reportDone over a failed note append = %v, want nil", err)
	}

	got := strings.Join(*warned, "\n")
	for _, want := range []string{"gt-work", "the host will not see this turn end"} {
		if !strings.Contains(got, want) {
			t.Errorf("warning %q does not name %q", got, want)
		}
	}
	agent, err := db.Show(intentTestAgentBead)
	if err != nil {
		t.Fatalf("show the agent bead: %v", err)
	}
	if got := beads.ParseAgentFields(agent.Description).ExitType; got != ExitCompleted {
		t.Errorf("agent bead exit_type = %q, want %q: the write after the failed note did not happen", got, ExitCompleted)
	}
}

// A run that fails before its turn ends still leaves the cleanup status on the
// work bead, with State and Exit empty: the host reads the note after the
// seat's sandbox town is gone, and the turn never ended.
func TestTurnEndNoteFromDoneCleanup(t *testing.T) {
	t.Parallel()
	r, db, warned := turnEndNoteRun(t, "gt-work")
	r.runEndAppender = db
	stop := errors.New("push failed")

	if got := r.failWithCleanupStatus(stop, unobservableGit{}, db, intentTestAgentBead, "unpushed"); got != stop {
		t.Fatalf("failWithCleanupStatus = %v, want the error it already had %v", got, stop)
	}
	if len(*warned) != 0 {
		t.Errorf("a recorded cleanup status warned: %v", *warned)
	}

	work, err := db.Show("gt-work")
	if err != nil {
		t.Fatalf("show the work bead: %v", err)
	}
	if got := strings.Count(work.Notes, land.TurnEndMarker); got != 1 {
		t.Fatalf("work bead holds %d TURN END notes, want 1:\n%s", got, work.Notes)
	}
	note, ok := land.ParseTurnEndNote(work.Notes, "gastown/polecats/nux")
	if !ok {
		t.Fatalf("the work bead's notes carry no note for the seat:\n%s", work.Notes)
	}
	if note.Cleanup != "has_unpushed" || note.State != "" || note.Exit != "" || !note.Ended.Equal(turnEndNoteAt) {
		t.Errorf("cleanup note = %+v, want cleanup has_unpushed, state and exit empty, ended %v", note, turnEndNoteAt)
	}
}

// A failed cleanup-status note append warns with the bead and the consequence,
// and the failed submission still returns the error it already had.
func TestTurnEndNoteFromDoneCleanupFails(t *testing.T) {
	t.Parallel()
	r, _, warned := turnEndNoteRun(t, "gt-work")
	r.runEndAppender = failingNotesAppender{err: errors.New("dolt unavailable")}
	stop := errors.New("push failed")

	if got := r.failWithCleanupStatus(stop, unobservableGit{}, &doneFakeCleanupUpdater{}, intentTestAgentBead, "unpushed"); got != stop {
		t.Fatalf("failWithCleanupStatus over a failed note append = %v, want the error it already had %v", got, stop)
	}

	got := strings.Join(*warned, "\n")
	for _, want := range []string{"gt-work", "the host will not see this turn end"} {
		if !strings.Contains(got, want) {
			t.Errorf("warning %q does not name %q", got, want)
		}
	}
}
