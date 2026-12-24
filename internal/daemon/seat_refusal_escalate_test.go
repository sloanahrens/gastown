package daemon

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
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
	comments := func(t *testing.T, f *seatEndFake) []beads.Comment {
		t.Helper()
		got, err := f.agentDB.Comments(endBead)
		require.NoError(t, err)
		return got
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
