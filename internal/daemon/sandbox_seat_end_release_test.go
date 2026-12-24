package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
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

// setStatus parks the bead at status, as a bead nobody holds already sits.
func setStatus(t *testing.T, f *seatEndFake, status beads.IssueStatus) {
	t.Helper()
	s := string(status)
	if err := f.agentDB.Update(endBead, beads.UpdateOptions{Status: &s}); err != nil {
		t.Fatal(err)
	}
}

// A deferred result releases its bead to open with no assignee and keeps the
// seat's note, whether the seat held the bead or nobody did. A bead another
// actor held when the host first read it, or took since, keeps that actor's
// status and assignee. A HELP escalation keeps the deferred status (gt-xz5oi2,
// gt-qxlclw, gt-6v3mix).
func TestNoBeadAccessSeatEndReleasesADeferredBead(t *testing.T) {
	t.Parallel()
	const (
		seat      = endRig + "/polecats/" + endPolecat
		other     = "gastown/polecats/other"
		deferred  = `{"bead_id":"` + endBead + `","status":"deferred"}`
		escalated = `{"bead_id":"` + endBead + `","status":"deferred","escalation":{"text":"HELP: a missing file\n\nSeverity: high"}}`
	)
	for _, tc := range []struct {
		name, result, holder, seen, status, assignee string
		before                                       func(t *testing.T, f *seatEndFake)
	}{
		// The first two are red on base: it writes status deferred on a deferred result.
		{"released", deferred, seat, seat, string(beads.StatusOpen), "", nil},
		{"nobody holds it", deferred, "", "", string(beads.StatusOpen), "", func(t *testing.T, f *seatEndFake) {
			setStatus(t, f, beads.StatusDeferred)
		}},
		{"another holder", deferred, other, seat, string(beads.StatusOpen), other, nil},
		// Red on base: the first read sees the other actor, so the release clears its claim and opens the bead (gt-6v3mix).
		{"another holder at first read", deferred, other, other, string(beads.StatusInProgress), other, func(t *testing.T, f *seatEndFake) {
			setStatus(t, f, beads.StatusInProgress)
		}},
		// The seat read does not read ESCALATED for the bead, so the deferred result reaches the status write (gt-qxlclw).
		{"with an escalation", escalated, seat, seat, string(beads.StatusDeferred), seat, func(t *testing.T, f *seatEndFake) {
			writeJSONFile(t, intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: endPolecat}.Path(f.town),
				intent.Record{SlungBead: endBead, TurnState: string(beads.AgentStateStuck), ExitType: done.ExitDeferred, LastWorkBead: endBead})
		}},
		// Red on base: the deferred result releases the closed bead to open (gt-90mm19).
		{"a closed bead, deferred result", deferred, seat, seat, string(beads.StatusClosed), seat, func(t *testing.T, f *seatEndFake) {
			setStatus(t, f, beads.StatusClosed)
		}},
		// Red on base: the escalation's deferred status is written over the closed bead (gt-90mm19).
		{"a closed bead, escalated result", escalated, seat, seat, string(beads.StatusClosed), seat, func(t *testing.T, f *seatEndFake) {
			setStatus(t, f, beads.StatusClosed)
		}},
	} {
		f := slungSeatEnd(t, tc.result)
		writeSeatOutbox(t, f.town, tc.result, "the seat's note\n")
		setHolder(t, f, tc.holder)
		if tc.before != nil {
			tc.before(t, f)
		}
		f.host.openRecoveryBeads = func([]string) beads.Client { return &raceClient{Client: f.agentDB, seen: tc.seen} }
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

// The retry releases on the holder the first pass read, so a bead another actor
// claimed between the passes keeps that actor's claim (gt-xz5oi2).
func TestNoBeadAccessSeatEndRetryKeepsALaterClaim(t *testing.T) {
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
	const other = "gastown/polecats/other"
	setHolder(t, f, other)
	race.seen = other
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
		t.Fatalf("retry pass kept the seat: %s", reason)
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if issue.Assignee != other {
		t.Errorf("bead assignee %q after the retry; want the later claim %q kept", issue.Assignee, other)
	}
}

// staleReadClient answers its first Show and fails the reads after it (gt-mo86jg).
type staleReadClient struct {
	beads.Client
	reads int
}

func (c *staleReadClient) Show(id string) (*beads.Issue, error) {
	c.reads--
	if c.reads < 0 {
		return nil, errors.New("dolt unavailable")
	}
	return c.Client.Show(id)
}

// A retry's status write reads the bead first: a failed read keeps it pending (gt-mo86jg).
func TestNoBeadAccessSeatEndRetryReadsTheBeadAtItsStatusWrite(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	seedSeatBead(t, f, "")
	seat := endRig + "/polecats/" + endPolecat
	setHolder(t, f, seat)
	writeSeatOutbox(t, f.town, `{"bead_id":"`+endBead+`","status":"deferred"}`, "the seat's note\n")
	f.host.openRecoveryBeads = func([]string) beads.Client {
		return &raceClient{Client: f.agentDB, seen: seat, refuse: true}
	}
	f.host.applySeatOutbox(endRig, endPolecat, endBead) // the first pass's release is refused: the status write stays pending
	f.host.openRecoveryBeads = func([]string) beads.Client { return &staleReadClient{Client: f.agentDB, reads: 1} }
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); !strings.HasPrefix(reason, outboxApplyReason) {
		t.Fatalf("failed re-read reason = %q, want it kept for %q", reason, outboxApplyReason)
	}
	if applied, _, err := readAppliedSeatOutbox(f.town, endRig, endPolecat); err != nil || len(applied.Pending) != 1 || applied.Pending[0] != seatOutboxStatusWrite {
		t.Fatalf("pending writes = %v (read %v); want the status write kept", applied.Pending, err)
	}
	setStatus(t, f, beads.StatusClosed)
	f.host.openRecoveryBeads = func([]string) beads.Client { return f.agentDB }
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
		t.Fatalf("retry pass kept the seat: %s", reason)
	}
	if applied, _, err := readAppliedSeatOutbox(f.town, endRig, endPolecat); err != nil || len(applied.Pending) != 0 {
		t.Fatalf("pending writes = %v (read %v); want the status write cleared", applied.Pending, err)
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if issue.Status != string(beads.StatusClosed) || issue.Assignee != seat {
		t.Errorf("closed between the passes: bead status %q, assignee %q; want both kept", issue.Status, issue.Assignee)
	}
}

// closeOnReadClient closes its bead after the first Show answers (gt-5239w7).
type closeOnReadClient struct {
	beads.Client
	beadID string
	done   bool
}

func (c *closeOnReadClient) Show(id string) (*beads.Issue, error) {
	issue, err := c.Client.Show(id)
	if err != nil || c.done {
		return issue, err
	}
	c.done = true
	closed := string(beads.StatusClosed)
	return issue, c.Client.Update(c.beadID, beads.UpdateOptions{Status: &closed})
}

// A bead closed during the first pass, after its opening read and before its
// status write, stays closed with its assignee (gt-5239w7).
func TestNoBeadAccessSeatEndKeepsABeadClosedMidPass(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	seedSeatBead(t, f, "")
	seat := endRig + "/polecats/" + endPolecat
	setHolder(t, f, seat)
	writeSeatOutbox(t, f.town, `{"bead_id":"`+endBead+`","status":"deferred"}`, "the seat's note\n")
	f.host.openRecoveryBeads = func([]string) beads.Client { return &closeOnReadClient{Client: f.agentDB, beadID: endBead} }
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
		t.Fatalf("the seat end refused its outbox: %s", reason)
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if issue.Status != string(beads.StatusClosed) || issue.Assignee != seat {
		t.Errorf("closed mid-pass: bead status %q, assignee %q; want both kept", issue.Status, issue.Assignee)
	}
}

// A follow-up seat's escalation that needs no change, its result, and its molecule (gt-wdbas4).
const (
	noChangeText   = "NO CHANGE NEEDED this bead: the fix is on main\n\nSeverity: low"
	noChangeResult = `{"bead_id":"` + endBead + `","status":"deferred","escalation":{"text":"NO CHANGE NEEDED this bead: the fix is on main\n\nSeverity: low"}}`
	noChangeMol    = "gt-wisp-zea81"

	mediumNoChangeText   = "NO CHANGE NEEDED this bead: the fix is on main\n\nSeverity: medium"
	mediumNoChangeResult = `{"bead_id":"` + endBead + `","status":"deferred","escalation":{"text":"NO CHANGE NEEDED this bead: the fix is on main\n\nSeverity: medium"}}`
	mediumHelpResult     = `{"bead_id":"` + endBead + `","status":"deferred","escalation":{"text":"HELP: a missing file\n\nSeverity: medium"}}`
)

// recordEscalatedStop seeds the seat's record as the poll's escalation stop leaves it.
func recordEscalatedStop(t *testing.T, f *seatEndFake) {
	t.Helper()
	writeJSONFile(t, intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: endPolecat}.Path(f.town),
		intent.Record{SlungBead: endBead, TurnState: string(beads.AgentStateStuck), ExitType: done.ExitEscalated, LastWorkBead: endBead})
}

// assigneeCloseClient refuses an unforced close of an assigned bead as bd does,
// while ForceCloseWithReason goes through.
type assigneeCloseClient struct {
	beads.Client
}

func (c *assigneeCloseClient) CloseWithReason(reason string, ids ...string) error {
	for _, id := range ids {
		issue, err := c.Client.Show(id)
		if err != nil {
			return err
		}
		if holder := strings.TrimSpace(issue.Assignee); holder != "" {
			return fmt.Errorf("cannot close %s: assignee is %q, actor is %q; reclaim or use --force to override", id, holder, "daemon")
		}
	}
	return c.Client.CloseWithReason(reason, ids...)
}

func (c *assigneeCloseClient) ForceCloseWithReason(reason string, ids ...string) error {
	return c.Client.ForceCloseWithReason(reason, ids...)
}

// closeRefusingClient refuses its first ForceCloseWithReason, as a store that
// fails a write does.
type closeRefusingClient struct {
	beads.Client
	refuse bool
}

func (c *closeRefusingClient) ForceCloseWithReason(reason string, ids ...string) error {
	if c.refuse {
		c.refuse = false
		return errors.New("dolt unavailable")
	}
	return c.Client.ForceCloseWithReason(reason, ids...)
}

func labelFollowup(t *testing.T, f *seatEndFake) {
	t.Helper()
	if err := f.agentDB.Update(endBead, beads.UpdateOptions{AddLabels: []string{land.FollowUpLabel}}); err != nil {
		t.Fatal(err)
	}
}

// attachMolecule gives the seat's bead a molecule root, noChangeMol, with one step.
func attachMolecule(t *testing.T, f *seatEndFake) {
	t.Helper()
	desc := "attached_molecule: " + noChangeMol
	for _, c := range []beads.CreateOptions{{ID: noChangeMol, Title: "molecule"}, {ID: "gt-wisp-step", Title: "step", Parent: noChangeMol}} {
		if _, err := f.agentDB.Create(c); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.agentDB.Update(endBead, beads.UpdateOptions{Description: &desc}); err != nil {
		t.Fatal(err)
	}
}

// A follow-up seat that needs no change closes its bead with its NO CHANGE NEEDED
// escalation as the reason, and ends its molecule. Without the label, or with
// another escalation, the bead keeps its status (gt-wdbas4, gt-yrohw3).
func TestNoBeadAccessSeatEndClosesANoChangeFollowup(t *testing.T) {
	t.Parallel()
	const helpResult = `{"bead_id":"` + endBead + `","status":"deferred","escalation":{"text":"HELP: a missing file\n\nSeverity: low"}}`
	for _, tc := range []struct {
		name, result, reason string
		label, mol           bool
		status               beads.IssueStatus
		before               func(*testing.T, *seatEndFake)
	}{
		{"needs no change", noChangeResult, "no-changes: " + noChangeText, true, true, beads.StatusClosed, nil},
		{"needs no change, assigned to its seat", noChangeResult, "no-changes: " + noChangeText, true, true, beads.StatusClosed, func(t *testing.T, f *seatEndFake) {
			setHolder(t, f, endRig+"/polecats/"+endPolecat)
		}},
		{"needs no change at medium severity", mediumNoChangeResult, "no-changes: " + mediumNoChangeText, true, true, beads.StatusClosed, nil},
		{"the poll already recorded its stop", mediumNoChangeResult, "no-changes: " + mediumNoChangeText, true, false, beads.StatusClosed, recordEscalatedStop},
		{"no follow-up label", noChangeResult, "", false, false, beads.StatusDeferred, nil},
		{"another escalation", helpResult, "", true, false, beads.StatusDeferred, nil},
		{"another escalation at medium severity", mediumHelpResult, "", true, false, beads.StatusOpen, nil},
	} {
		f := slungSeatEnd(t, tc.result)
		if tc.label {
			labelFollowup(t, f)
		}
		if tc.mol {
			attachMolecule(t, f)
		}
		if tc.before != nil {
			tc.before(t, f)
		}
		f.host.openRecoveryBeads = func([]string) beads.Client { return &assigneeCloseClient{Client: f.agentDB} }
		if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
			t.Errorf("%s: the seat end kept the seat: %s", tc.name, reason)
		}
		issue, err := f.agentDB.Show(endBead)
		if err != nil {
			t.Fatal(err)
		}
		if issue.Status != string(tc.status) || issue.CloseReason != tc.reason {
			t.Errorf("%s: status %q, close reason %q; want %q, %q", tc.name, issue.Status, issue.CloseReason, tc.status, tc.reason)
		}
		if tc.mol {
			root, err := f.agentDB.Show(noChangeMol)
			if err != nil {
				t.Fatal(err)
			}
			if root.Status != string(beads.StatusClosed) || root.CloseReason != "work bead closed" {
				t.Errorf("%s: molecule %q status %q, close reason %q; want closed with the reason gt bead close records", tc.name, noChangeMol, root.Status, root.CloseReason)
			}
		}
	}
}

// A refused close stays pending with its reason on the record, and the retry
// closes the bead with that reason (gt-wdbas4).
func TestNoBeadAccessSeatEndRetriesAFailedNoChangeClose(t *testing.T) {
	t.Parallel()
	const want = "no-changes: " + noChangeText
	f := slungSeatEnd(t, noChangeResult)
	labelFollowup(t, f)
	f.host.openRecoveryBeads = func([]string) beads.Client { return &closeRefusingClient{Client: f.agentDB, refuse: true} }
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); !strings.HasPrefix(reason, outboxApplyReason) {
		t.Fatalf("first pass reason = %q, want it kept for %q", reason, outboxApplyReason)
	}
	if applied, _, err := readAppliedSeatOutbox(f.town, endRig, endPolecat); err != nil || applied.CloseReason != want {
		t.Fatalf("applied close reason = %q (read %v); want %q", applied.CloseReason, err, want)
	}
	f.host.openRecoveryBeads = func([]string) beads.Client { return f.agentDB }
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
		t.Fatalf("retry pass kept the seat: %s", reason)
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if issue.Status != string(beads.StatusClosed) || issue.CloseReason != want {
		t.Errorf("status %q, close reason %q; want closed with %q", issue.Status, issue.CloseReason, want)
	}
}

// A retry that finds another actor holding the bead writes nothing and logs one line naming the holder (gt-r6beu6).
func TestNoBeadAccessSeatEndRetryKeepsAnotherHoldersNoChangeBead(t *testing.T) {
	t.Parallel()
	f := slungSeatEnd(t, noChangeResult)
	labelFollowup(t, f)
	const other = "gastown/polecats/other"
	setHolder(t, f, endRig+"/polecats/"+endPolecat)
	f.host.openRecoveryBeads = func([]string) beads.Client { return &closeRefusingClient{Client: f.agentDB, refuse: true} }
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); !strings.HasPrefix(reason, outboxApplyReason) {
		t.Fatalf("first pass reason = %q, want it kept for %q", reason, outboxApplyReason)
	}
	setHolder(t, f, other)
	var logs bytes.Buffer
	f.host.d.logger = log.New(&logs, "", 0)
	f.host.openRecoveryBeads = func([]string) beads.Client { return &assigneeCloseClient{Client: f.agentDB} }
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
		t.Fatalf("retry pass kept the seat: %s", reason)
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if issue.Status == string(beads.StatusClosed) || issue.CloseReason != "" || issue.Assignee != other {
		t.Errorf("bead status %q, close reason %q, assignee %q; want it open and unclosed, held by %q",
			issue.Status, issue.CloseReason, issue.Assignee, other)
	}
	if n := strings.Count(logs.String(), other); n != 1 {
		t.Errorf("log lines naming the holder %q = %d, want one: %q", other, n, logs.String())
	}
}
