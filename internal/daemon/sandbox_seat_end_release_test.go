package daemon

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// raceClient is the bead store of a race: a read answers with the holder seen,
// and the first release fails while refuse is set.
type raceClient struct {
	beads.Client
	seen   string
	refuse bool
}

func (c *raceClient) Show(id string) (*beads.Issue, error) {
	issue, err := c.Client.Show(id)
	if err != nil {
		return nil, err
	}
	issue.Assignee = c.seen
	return issue, nil
}

func (c *raceClient) ReleaseIfAssignee(id, expected string) (bool, error) {
	if c.refuse {
		c.refuse = false
		return false, errors.New("dolt unavailable")
	}
	return c.Client.ReleaseIfAssignee(id, expected)
}

// setHolder makes holder the bead's assignee, as the sling that gave the seat its bead did.
func setHolder(t *testing.T, f *seatEndFake, holder string) {
	t.Helper()
	if err := f.agentDB.Update(endBead, beads.UpdateOptions{Assignee: &holder}); err != nil {
		t.Fatal(err)
	}
}

// A deferred result releases its bead to open with no assignee and keeps the
// seat's note. A bead another actor took since the host read it keeps that
// actor's status and assignee. A HELP escalation keeps the deferred status
// (gt-xz5oi2, gt-qxlclw).
func TestNoBeadAccessSeatEndReleasesADeferredBead(t *testing.T) {
	t.Parallel()
	const (
		seat      = endRig + "/polecats/" + endPolecat
		other     = "gastown/polecats/other"
		deferred  = `{"bead_id":"` + endBead + `","status":"deferred"}`
		escalated = `{"bead_id":"` + endBead + `","status":"deferred","escalation":{"text":"HELP: a missing file\n\nSeverity: high"}}`
	)
	for _, tc := range []struct{ name, result, holder, status, assignee string }{
		{"released", deferred, seat, string(beads.StatusOpen), ""},
		{"another holder", deferred, other, string(beads.StatusOpen), other},
		{"with an escalation", escalated, seat, string(beads.StatusDeferred), seat},
	} {
		f := slungSeatEnd(t, tc.result)
		writeSeatOutbox(t, f.town, tc.result, "the seat's note\n")
		setHolder(t, f, tc.holder)
		f.host.openRecoveryBeads = func([]string) beads.Client { return &raceClient{Client: f.agentDB, seen: seat} }
		if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
			t.Errorf("%s: the seat end refused its outbox: %s", tc.name, reason)
		}
		issue, err := f.agentDB.Show(endBead)
		if err != nil {
			t.Fatal(err)
		}
		if issue.Status != tc.status || issue.Assignee != tc.assignee || !strings.Contains(issue.Notes, "the seat's note") {
			t.Errorf("%s: status %q, assignee %q, notes %q; want status %q, assignee %q, the seat's note",
				tc.name, issue.Status, issue.Assignee, issue.Notes, tc.status, tc.assignee)
		}
	}
}

// A release the store refused is kept as the pending status write, and the
// later pass makes it (gt-xz5oi2).
func TestNoBeadAccessSeatEndRetriesAFailedRelease(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	seedSeatBead(t, f, "")
	seat := endRig + "/polecats/" + endPolecat
	setHolder(t, f, seat)
	writeSeatOutbox(t, f.town, `{"bead_id":"`+endBead+`","status":"deferred"}`, "the seat's note\n")
	race := &raceClient{Client: f.agentDB, seen: seat, refuse: true}
	f.host.openRecoveryBeads = func([]string) beads.Client { return race }
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); !strings.HasPrefix(reason, outboxApplyReason) {
		t.Fatalf("first pass reason = %q, want it kept for %q", reason, outboxApplyReason)
	}
	applied, _, err := readAppliedSeatOutbox(f.town, endRig, endPolecat)
	if err != nil || len(applied.Pending) != 1 || applied.Pending[0] != seatOutboxStatusWrite {
		t.Fatalf("pending writes = %v (read %v); want the status write", applied.Pending, err)
	}
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
		t.Fatalf("retry pass kept the seat: %s", reason)
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if issue.Status != string(beads.StatusOpen) || issue.Assignee != "" {
		t.Errorf("bead status %q, assignee %q; want the retry to release it to open with no assignee", issue.Status, issue.Assignee)
	}
}
