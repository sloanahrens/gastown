package daemon

import (
	"bytes"
	"errors"
	"log"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/stretchr/testify/require"
)

// refusalCreateClient is the bead client of a town whose create errors: every
// read is the fixture's own, and an escalation bead cannot be filed (gt-ezxl3r).
type refusalCreateClient struct {
	beads.Client
	err error
}

func (c refusalCreateClient) Create(beads.CreateOptions) (*beads.Issue, error) {
	return nil, c.err
}

// TestEscalateSeatRefusal (gt-ezxl3r): a host refusal raises one escalation from
// the actor carrying its text, origin's own refusal (no text) raises none, and an
// escalation the bead client cannot file returns the create's error.
func TestEscalateSeatRefusal(t *testing.T) {
	t.Parallel()
	const refusal = "the host refuses the submission: origin's tip is not the reported head"
	seatAddress := endRig + "/polecats/" + endPolecat
	createErr := errors.New("bd create: database locked")
	tests := []struct {
		name      string
		refusal   string
		createErr error
		want      int
		wantErr   error
	}{
		{"a refusal raises one escalation", refusal, nil, 1, nil},
		{"an empty refusal raises none", "", nil, 0, nil},
		{"a failed escalation returns its error", refusal, createErr, 0, createErr},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			if tc.createErr != nil {
				f.host.openRecoveryBeads = func([]string) beads.Client {
					return refusalCreateClient{Client: f.agentDB, err: tc.createErr}
				}
			}
			err := f.host.escalateSeatRefusal(endBead, seatAddress, nil, outbox.Result{}, outbox.OriginTip{Refusal: tc.refusal})
			require.ErrorIs(t, err, tc.wantErr)
			escalations, listErr := beads.ListEscalations(f.agentDB)
			require.NoError(t, listErr)
			require.Len(t, escalations, tc.want)
			for _, esc := range escalations {
				fields := beads.ParseEscalationFields(esc.Description)
				require.Equal(t, seatAddress, fields.EscalatedBy)
				require.Equal(t, tc.refusal, fields.Reason)
				require.Equal(t, endBead, fields.RelatedBead)
			}
		})
	}
}

// refusalCommentClient is the bead client whose comment read or write fails;
// every other call is the fixture's own (gt-yb4nf2).
type refusalCommentClient struct {
	beads.Client
	readErr, writeErr error
}

func (c refusalCommentClient) Comments(string) ([]beads.Comment, error) {
	return nil, c.readErr
}

func (c refusalCommentClient) AddCommentAs(string, string, string) error {
	return c.writeErr
}

// TestSeatRefusalComment (gt-yb4nf2): an unchecked refusal comments the
// submission head, the read-and-build sentence and each box still unticked on
// the bead with its tick command, once for one text. The same refusal with a
// new submitted_at adds none, another refusal adds no comment, a bead with
// every box ticked gets none, and a failed read or write of the comments is
// returned.
func TestSeatRefusalComment(t *testing.T) {
	t.Parallel()
	// The seat ticks index 0 in its result, and the host writes none of its ticks.
	const boxes = "- [ ] write the parser\n- [x] keep the old format\n- [ ] add the tick comment"
	const readAndBuild = "The bead changed after your check. Read TASK.md again, build what each box below names if your branch lacks it, then tick it; never tick a box for work that is not there."
	seatAddress := endRig + "/polecats/" + endPolecat
	submitted := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)
	dbErr := errors.New("bd comments: database locked")
	unchecked := outbox.OriginTip{Head: endSubmittedHead, Refusal: "bead " + endBead + " has 2 unchecked acceptance criteria", Unchecked: true}
	result := func(at time.Time) outbox.Result {
		return outbox.Result{Status: outbox.StatusDone, Ticked: []int{0}, Submission: &outbox.Submission{Branch: endBranch, Head: endSubmittedHead, Target: "main", SubmittedAt: at}}
	}
	fakeWith := func(t *testing.T, acceptance string) (*seatEndFake, *beads.Issue) {
		t.Helper()
		f := newSeatEndFake(t)
		issue := beads.Issue{ID: endBead, Title: "seat", AcceptanceCriteria: acceptance}
		f.agentDB.Seed(issue)
		return f, &issue
	}
	fake := func(t *testing.T) (*seatEndFake, *beads.Issue) {
		return fakeWith(t, boxes)
	}
	// Only the unchecked-boxes comments count: a hand-back also notes the bead (gt-ynp95h).
	comments := func(t *testing.T, f *seatEndFake) []beads.Comment {
		t.Helper()
		got, err := f.agentDB.Comments(endBead)
		require.NoError(t, err)
		var kept []beads.Comment
		for _, c := range got {
			if strings.HasPrefix(c.Text, "refused submission head ") {
				kept = append(kept, c)
			}
		}
		return kept
	}

	t.Run("each unticked box with its tick command, once for a submission judged twice", func(t *testing.T) {
		t.Parallel()
		f, issue := fake(t)
		require.NoError(t, f.host.escalateSeatRefusal(endBead, seatAddress, issue, result(submitted), unchecked))
		require.NoError(t, f.host.escalateSeatRefusal(endBead, seatAddress, issue, result(submitted), unchecked))
		got := comments(t, f)
		require.Len(t, got, 1)
		require.Equal(t, patrolscan.Actor, got[0].Author)
		require.True(t, strings.HasPrefix(got[0].Text, "refused submission head "+endSubmittedHead+"\n"+readAndBuild+"\n"))
		require.Contains(t, got[0].Text, "- [ ] write the parser\n  tick: gt bead tick "+endBead+` "write the parser"`)
		require.Contains(t, got[0].Text, "- [ ] add the tick comment\n  tick: gt bead tick "+endBead+` "add the tick comment"`)
		require.NotContains(t, got[0].Text, "keep the old format")
	})
	t.Run("a new submitted_at of the same head adds no comment", func(t *testing.T) {
		t.Parallel()
		f, issue := fake(t)
		require.NoError(t, f.host.escalateSeatRefusal(endBead, seatAddress, issue, result(submitted), unchecked))
		require.NoError(t, f.host.escalateSeatRefusal(endBead, seatAddress, issue, result(submitted.Add(time.Minute)), unchecked))
		require.Len(t, comments(t, f), 1)
	})
	t.Run("a bead with every box ticked gets no comment", func(t *testing.T) {
		t.Parallel()
		f, issue := fakeWith(t, "- [x] write the parser\n- [x] keep the old format")
		require.NoError(t, f.host.escalateSeatRefusal(endBead, seatAddress, issue, result(submitted), unchecked))
		require.Empty(t, comments(t, f))
	})
	t.Run("an unchecked refusal with no submission adds no comment", func(t *testing.T) {
		t.Parallel()
		f, issue := fake(t)
		require.NoError(t, f.host.escalateSeatRefusal(endBead, seatAddress, issue, outbox.Result{}, unchecked))
		require.Empty(t, comments(t, f))
	})
	t.Run("another refusal adds no comment and raises its escalation", func(t *testing.T) {
		t.Parallel()
		f, issue := fake(t)
		tip := outbox.OriginTip{Head: endSubmittedHead, Refusal: "the host refuses the submission: origin's tip is not the reported head"}
		require.NoError(t, f.host.escalateSeatRefusal(endBead, seatAddress, issue, result(submitted), tip))
		require.Empty(t, comments(t, f))
		escalations, err := beads.ListEscalations(f.agentDB)
		require.NoError(t, err)
		require.Len(t, escalations, 1)
	})
	for _, tc := range []struct {
		name   string
		client refusalCommentClient
	}{
		{"a failed read of the comments is returned", refusalCommentClient{readErr: dbErr}},
		{"a failed comment is returned", refusalCommentClient{writeErr: dbErr}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, issue := fake(t)
			tc.client.Client = f.agentDB
			f.host.openRecoveryBeads = func([]string) beads.Client { return tc.client }
			err := f.host.escalateSeatRefusal(endBead, seatAddress, issue, result(submitted), unchecked)
			require.ErrorIs(t, err, dbErr)
		})
	}
}

// handBackNoticeClient refuses the comment that notes a hand-back, every other
// call answering as the store does (gt-ynp95h).
type handBackNoticeClient struct {
	beads.Client
	err error
}

func (c handBackNoticeClient) AddCommentAs(id, actor, text string) error {
	if strings.Contains(text, "daemon handed this bead back") {
		return c.err
	}
	return c.Client.AddCommentAs(id, actor, text)
}

// TestSeatHandBack (gt-ynp95h): an unchecked refusal of boxes the bead still holds
// unticked is handed back once, not escalated: the first hand-back leaves its
// escalation closed and notes the bead; the same submission judged again files
// nothing; a later submission opens one; another refusal and a seat HELP stay
// open; a failed step is returned and only a hand-back that happened is remembered.
func TestSeatHandBack(t *testing.T) {
	t.Parallel()
	const boxes = "- [ ] write the parser\n- [x] keep the old format"
	seat := endRig + "/polecats/" + endPolecat
	at := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)
	unchecked := outbox.OriginTip{Head: endSubmittedHead, Refusal: "bead " + endBead + " has 1 unchecked acceptance criteria after the seat's ticks", Unchecked: true}
	refused := func(at time.Time) outbox.Result {
		return outbox.Result{Status: outbox.StatusDone, Submission: &outbox.Submission{Branch: endBranch, Head: endSubmittedHead, Target: "main", SubmittedAt: at}}
	}
	fake := func(t *testing.T) (*seatEndFake, *beads.Issue) {
		t.Helper()
		f := newSeatEndFake(t)
		f.host.d.clock = newFixedClock()
		issue := beads.Issue{ID: endBead, Title: "seat", AcceptanceCriteria: boxes}
		f.agentDB.Seed(issue)
		return f, &issue
	}
	// counts returns the open and the closed escalations of every rig.
	counts := func(t *testing.T, f *seatEndFake) (open, closed int) {
		t.Helper()
		for _, esc := range outboxPollEscalations(t, f.agentDB) {
			if beads.IssueStatus(esc.Status).IsTerminal() {
				closed++
			} else {
				open++
			}
		}
		return open, closed
	}

	t.Run("an unchecked refusal writes the notice and leaves a closed escalation, none open", func(t *testing.T) {
		t.Parallel()
		f, issue := fake(t)
		require.NoError(t, f.host.escalateSeatRefusal(endBead, seat, issue, refused(at), unchecked))
		open, closed := counts(t, f)
		require.Zero(t, open)
		require.Equal(t, 1, closed)
		got, err := f.agentDB.Comments(endBead)
		require.NoError(t, err)
		require.True(t, slices.ContainsFunc(got, func(c beads.Comment) bool {
			return strings.Contains(c.Text, "daemon handed this bead back")
		}))
	})
	t.Run("a submission judged twice files nothing", func(t *testing.T) {
		t.Parallel()
		f, issue := fake(t)
		for range 2 {
			require.NoError(t, f.host.escalateSeatRefusal(endBead, seat, issue, refused(at), unchecked))
		}
		open, closed := counts(t, f)
		require.Zero(t, open)
		require.Equal(t, 1, closed)
	})
	// laterLine is the log line a later submission's escalation leaves (gt-hwszml).
	laterLine := "seat hand-back: " + endBead + ": 1 unchecked box(es) again, escalated and not handed back\n"
	t.Run("a later submission's refusal opens an escalation and leaves the first closed", func(t *testing.T) {
		t.Parallel()
		f, issue := fake(t)
		var logs bytes.Buffer
		f.host.d.logger = log.New(&logs, "", 0)
		require.NoError(t, f.host.escalateSeatRefusal(endBead, seat, issue, refused(at), unchecked))
		require.NotContains(t, logs.String(), "again, escalated and not handed back")
		for range 2 {
			require.NoError(t, f.host.escalateSeatRefusal(endBead, seat, issue, refused(at.Add(time.Minute)), unchecked))
		}
		open, closed := counts(t, f)
		require.Equal(t, 1, open)
		require.Equal(t, 1, closed)
		require.Equal(t, 1, strings.Count(logs.String(), laterLine))
	})
	t.Run("another refusal and a seat HELP stay open", func(t *testing.T) {
		t.Parallel()
		f, issue := fake(t)
		tip := outbox.OriginTip{Head: endSubmittedHead, Refusal: "the host refuses the submission: origin's tip is not the reported head"}
		require.NoError(t, f.host.escalateSeatRefusal(endBead, seat, issue, refused(at), tip))
		require.NoError(t, f.host.outboxPollEscalate(endBead, seat, "HELP: the seat is stuck on the gate"))
		open, closed := counts(t, f)
		require.Equal(t, 2, open)
		require.Zero(t, closed)
	})
	t.Run("a record that cannot be read is returned and files nothing", func(t *testing.T) {
		t.Parallel()
		f, issue := fake(t)
		rec, err := handBackRecordFor(f.host.town())
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(rec.path, []byte("not json"), 0o600))
		require.Error(t, f.host.escalateSeatRefusal(endBead, seat, issue, refused(at), unchecked))
		open, closed := counts(t, f)
		require.Zero(t, open+closed)
	})
	t.Run("a failed escalation is returned, records nothing, and the retry hands the bead back", func(t *testing.T) {
		t.Parallel()
		f, issue := fake(t)
		createErr := errors.New("bd create: database locked")
		f.host.openRecoveryBeads = func([]string) beads.Client { return refusalCreateClient{Client: f.agentDB, err: createErr} }
		require.ErrorIs(t, f.host.escalateSeatRefusal(endBead, seat, issue, refused(at), unchecked), createErr)
		f.host.openRecoveryBeads = func([]string) beads.Client { return f.agentDB }
		require.NoError(t, f.host.escalateSeatRefusal(endBead, seat, issue, refused(at), unchecked))
		open, closed := counts(t, f)
		require.Zero(t, open)
		require.Equal(t, 1, closed)
	})
	// notes counts the hand-back notices on the bead.
	notes := func(t *testing.T, f *seatEndFake) int {
		t.Helper()
		got, err := f.agentDB.Comments(endBead)
		require.NoError(t, err)
		n := 0
		for _, c := range got {
			if strings.Contains(c.Text, "daemon handed this bead back") {
				n++
			}
		}
		return n
	}
	handed := []string{"write the parser"}

	t.Run("a record directory that cannot be made is returned and hands nothing back", func(t *testing.T) {
		t.Parallel()
		f, issue := fake(t)
		require.NoError(t, os.WriteFile(constants.TownRuntimePath(f.host.town()), []byte("not a directory"), 0o600))
		require.Error(t, f.host.escalateSeatRefusal(endBead, seat, issue, refused(at), unchecked))
		open, closed := counts(t, f)
		require.Zero(t, open+closed)
		require.Zero(t, notes(t, f))
	})
	t.Run("a later submission whose escalation fails is returned, and the record still reads it as later", func(t *testing.T) {
		t.Parallel()
		f, issue := fake(t)
		var logs bytes.Buffer
		f.host.d.logger = log.New(&logs, "", 0)
		require.NoError(t, f.host.escalateSeatRefusal(endBead, seat, issue, refused(at), unchecked))
		createErr := errors.New("bd create: database locked")
		f.host.openRecoveryBeads = func([]string) beads.Client { return refusalCreateClient{Client: f.agentDB, err: createErr} }
		later := at.Add(time.Minute)
		require.ErrorIs(t, f.host.escalateSeatRefusal(endBead, seat, issue, refused(later), unchecked), createErr)
		require.NotContains(t, logs.String(), "again, escalated and not handed back")
		rec, err := handBackRecordFor(f.host.town())
		require.NoError(t, err)
		kind, err := rec.classify(endBead, handed, endSubmittedHead, later)
		require.NoError(t, err)
		require.Equal(t, handBackLaterSubmission, kind)
	})
	t.Run("a failed hand-back note is returned, keeps the entry, and the same submission files nothing", func(t *testing.T) {
		t.Parallel()
		f, issue := fake(t)
		noteErr := errors.New("bd comments add: database locked")
		f.host.openRecoveryBeads = func([]string) beads.Client { return handBackNoticeClient{Client: f.agentDB, err: noteErr} }
		require.ErrorIs(t, f.host.escalateSeatRefusal(endBead, seat, issue, refused(at), unchecked), noteErr)
		open, closed := counts(t, f)
		require.Zero(t, open)
		require.Equal(t, 1, closed)
		require.Zero(t, notes(t, f))
		f.host.openRecoveryBeads = func([]string) beads.Client { return f.agentDB }
		require.NoError(t, f.host.escalateSeatRefusal(endBead, seat, issue, refused(at), unchecked))
		open, closed = counts(t, f)
		require.Zero(t, open)
		require.Equal(t, 1, closed)
		require.Zero(t, notes(t, f))
	})
	t.Run("a failed record write closes no escalation, and the retry hands the bead back", func(t *testing.T) {
		t.Parallel()
		f, issue := fake(t)
		writeErr := errors.New("disk full")
		f.host.openHandBackRecord = func(town string) (*handBackRecord, error) {
			rec, err := handBackRecordFor(town)
			if err != nil {
				return nil, err
			}
			rec.write = func(string, any) error { return writeErr }
			return rec, nil
		}
		require.ErrorIs(t, f.host.escalateSeatRefusal(endBead, seat, issue, refused(at), unchecked), writeErr)
		open, closed := counts(t, f)
		require.Zero(t, open+closed)
		require.Zero(t, notes(t, f))
		f.host.openHandBackRecord = nil
		require.NoError(t, f.host.escalateSeatRefusal(endBead, seat, issue, refused(at), unchecked))
		open, closed = counts(t, f)
		require.Zero(t, open)
		require.Equal(t, 1, closed)
		require.Equal(t, 1, notes(t, f))
	})
	t.Run("a failed close forgets the entry, so the retry hands the bead back", func(t *testing.T) {
		t.Parallel()
		f, issue := fake(t)
		closeErr := errors.New("bd close: database locked")
		f.host.openRecoveryBeads = func([]string) beads.Client { return failingEscalationCloseClient{Client: f.agentDB, err: closeErr} }
		require.ErrorIs(t, f.host.escalateSeatRefusal(endBead, seat, issue, refused(at), unchecked), closeErr)
		f.host.openRecoveryBeads = func([]string) beads.Client { return f.agentDB }
		require.NoError(t, f.host.escalateSeatRefusal(endBead, seat, issue, refused(at), unchecked))
		open, closed := counts(t, f)
		require.Zero(t, open)
		require.Equal(t, 1, closed)
		require.Equal(t, 1, notes(t, f))
	})
	t.Run("an unchecked refusal with every box ticked is escalated, not handed back", func(t *testing.T) {
		t.Parallel()
		f := newSeatEndFake(t)
		f.host.d.clock = newFixedClock()
		issue := beads.Issue{ID: endBead, Title: "seat", AcceptanceCriteria: "- [x] write the parser"}
		f.agentDB.Seed(issue)
		require.NoError(t, f.host.escalateSeatRefusal(endBead, seat, &issue, refused(at), unchecked))
		open, closed := counts(t, f)
		require.Equal(t, 1, open)
		require.Zero(t, closed)
		require.Zero(t, notes(t, f))
	})
}
