package daemon

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/notify"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/stretchr/testify/require"
)

// TestHandBackRecord (gt-txmk1c): first, same and later submissions are told
// apart after a reload; a failed read, parse or write is returned, never read as
// first; the notice logs one line, comments, and returns a failed comment.
func TestHandBackRecord(t *testing.T) {
	t.Parallel()
	boxes := []string{"- [ ] the gate is green"}
	at := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)

	t.Run("first, same and later submissions are told apart after a reload", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "hand-back.json")
		kind, err := newHandBackRecord(path).classify("gt-1", boxes, "abc", at)
		require.NoError(t, err)
		require.Equal(t, handBackFirst, kind)
		require.NoError(t, newHandBackRecord(path).record("gt-1", boxes, "abc", at))

		reloaded := newHandBackRecord(path)
		for _, tc := range []struct {
			name  string
			boxes []string
			head  string
			at    time.Time
			want  handBackKind
		}{
			{"same submission again", boxes, "abc", at, handBackSameSubmission},
			{"later head", boxes, "def", at, handBackLaterSubmission},
			{"later submitted_at", boxes, "abc", at.Add(time.Minute), handBackLaterSubmission},
			{"other box list is first", []string{"- [ ] other"}, "abc", at, handBackFirst},
		} {
			kind, err := reloaded.classify("gt-1", tc.boxes, tc.head, tc.at)
			require.NoError(t, err, tc.name)
			require.Equal(t, tc.want, kind, tc.name)
		}
	})

	for _, tc := range []struct {
		name, body string
		dir        bool
	}{
		{"unreadable record", "", true},
		{"record does not parse", "not json", false},
		{"record holds no object", "null", false},
	} {
		t.Run("a failed read is returned: "+tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "hand-back.json")
			if tc.dir {
				require.NoError(t, os.Mkdir(path, 0o700))
			} else {
				require.NoError(t, os.WriteFile(path, []byte(tc.body), 0o600))
			}
			_, err := newHandBackRecord(path).classify("gt-1", boxes, "abc", at)
			require.Error(t, err)
			require.Error(t, newHandBackRecord(path).record("gt-1", boxes, "abc", at))
		})
	}

	t.Run("a failed write is returned", func(t *testing.T) {
		t.Parallel()
		rec := newHandBackRecord(filepath.Join(t.TempDir(), "hand-back.json"))
		rec.write = func(string, any) error { return errors.New("disk full") }
		require.ErrorContains(t, rec.record("gt-1", boxes, "abc", at), "disk full")
	})

	t.Run("the notice logs one line and comments on the bead", func(t *testing.T) {
		t.Parallel()
		var logged bytes.Buffer
		var bead, text string
		comment := func(b, s string) error { bead, text = b, s; return nil }
		require.NoError(t, handBackNotice(log.New(&logged, "", 0), comment, "gt-1", boxes))
		require.Equal(t, 1, strings.Count(logged.String(), "\n"))
		require.Equal(t, "gt-1", bead)
		require.Contains(t, text, "handed this bead back")
		require.Contains(t, text, boxes[0])
	})

	t.Run("a failed comment is returned", func(t *testing.T) {
		t.Parallel()
		commentErr := errors.New("bd comments add: database locked")
		err := handBackNotice(log.New(&bytes.Buffer{}, "", 0), func(string, string) error { return commentErr }, "gt-1", boxes)
		require.ErrorIs(t, err, commentErr)
	})
}

// failingEscalationCloseClient refuses the escalation close, every other call
// answering as the store does.
type failingEscalationCloseClient struct {
	beads.Client
	err error
}

func (c failingEscalationCloseClient) CloseWithReason(string, ...string) error { return c.err }

// TestHandBackEscalation (gt-gxi2nx): a hand-back files one closed low
// escalation as the seat about its bead, and closes an open one of the same
// request rather than duplicating it; a failed list, create or close is returned.
func TestHandBackEscalation(t *testing.T) {
	t.Parallel()
	const refusal, seat = "the refusal: unchecked acceptance boxes", endRig + "/polecats/" + endPolecat
	newHost := func(t *testing.T) *seatEndFake {
		t.Helper()
		f := newSeatEndFake(t)
		f.host.d.clock = newFixedClock()
		return f
	}

	t.Run("one closed escalation carries the seat and bead", func(t *testing.T) {
		t.Parallel()
		f := newHost(t)
		require.NoError(t, f.host.handBackEscalation(endBead, seat, refusal))
		all := outboxPollEscalations(t, f.agentDB)
		require.Len(t, all, 1)
		esc := all[0]
		require.True(t, beads.IssueStatus(esc.Status).IsTerminal())
		fields := beads.ParseEscalationFields(esc.Description)
		require.Equal(t, config.SeverityLow, fields.Severity)
		require.Equal(t, seat, fields.EscalatedBy)
		require.Equal(t, endBead, fields.RelatedBead)
		require.Equal(t, refusal, fields.Reason)
		require.Equal(t, notify.FingerprintLabel(seatEscalationKey(endBead, refusal)), fields.Fingerprint)
		require.Contains(t, esc.CloseReason, "hand-back")
		verdict, err := patrolscan.SeatEscalationHold(
			patrolscan.AgentRecord{State: "stuck", ExitType: patrolscan.ExitEscalated},
			endRig, endPolecat, endBead,
			func() ([]patrolscan.Escalation, error) {
				return []patrolscan.Escalation{{ID: esc.ID, EscalatedBy: fields.EscalatedBy,
					RelatedBead: fields.RelatedBead, Open: false, CloseReason: esc.CloseReason}}, nil
			})
		require.NoError(t, err)
		require.Equal(t, patrolscan.EscalationResolved, verdict.Verdict)
	})

	t.Run("an open escalation of the same fingerprint is closed, not duplicated", func(t *testing.T) {
		t.Parallel()
		f := newHost(t)
		seeded, err := beads.CreateEscalationBead(f.agentDB, seatEscalationHeadline(refusal), &beads.EscalationFields{
			Severity: config.SeverityLow, Reason: refusal, Source: seatEscalationSource,
			EscalatedBy: seat, RelatedBead: endBead, Fingerprint: notify.FingerprintLabel(seatEscalationKey(endBead, refusal)),
		})
		require.NoError(t, err)
		require.NoError(t, f.host.handBackEscalation(endBead, seat, refusal))
		all := outboxPollEscalations(t, f.agentDB)
		require.Len(t, all, 1)
		require.Equal(t, seeded.ID, all[0].ID)
		require.True(t, beads.IssueStatus(all[0].Status).IsTerminal())
	})

	boom := errors.New("bd: database locked")
	for _, tc := range []struct {
		name string
		wrap func(beads.Client) beads.Client
	}{
		{"a failed list is returned", func(c beads.Client) beads.Client { return failingListClient{Client: c, err: boom} }},
		{"a failed create is returned", func(c beads.Client) beads.Client { return failingEscalationClient{Client: c, err: boom} }},
		{"a failed close is returned", func(c beads.Client) beads.Client { return failingEscalationCloseClient{Client: c, err: boom} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newHost(t)
			f.host.openRecoveryBeads = func([]string) beads.Client { return tc.wrap(f.agentDB) }
			require.ErrorIs(t, f.host.handBackEscalation(endBead, seat, refusal), boom)
		})
	}
}
