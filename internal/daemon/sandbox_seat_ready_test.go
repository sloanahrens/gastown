package daemon

import (
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/outbox"
)

// seatOutboxSubmission is result.json carrying the branch a file-mode gt done
// pushed, the shape the host writes the READY TO LAND block from.
func seatOutboxSubmission() string {
	return `{"bead_id":"` + endBead + `","status":"done",` +
		`"submission":{"branch":"` + endBranch + `",` +
		`"head":"` + endSubmittedHead + `",` +
		`"target":"main","submitted_at":"2026-11-16T18:40:48Z"}}`
}

// TestNoBeadAccessSeatEndReadyBlockNeedsTheOriginTip: the block is written only
// when origin's tip of the branch, read from the rig's bare repo, is the reported
// head. Origin's own answer is reported and never asked again; a failed read
// keeps the seat and is retried (gt-e1sd0v).
func TestNoBeadAccessSeatEndReadyBlockNeedsTheOriginTip(t *testing.T) {
	t.Parallel()
	const otherHead = "fedcba9876543210fedcba9876543210fedcba98"
	tests := []struct {
		name        string
		refs        []git.RemoteRef
		err         error
		wantKept    bool // the first pass keeps the seat
		wantRetried bool // the second, with origin holding the head, writes the block
		wantLog     string
	}{
		{"a tip at another commit", []git.RemoteRef{{Name: "refs/heads/" + endBranch, Hash: otherHead}}, nil, false, false, "is at " + otherHead + ", not the reported head " + endSubmittedHead},
		{"a branch origin does not hold", []git.RemoteRef{{Name: "refs/heads/main", Hash: otherHead}}, nil, false, false, `origin holds no branch "` + endBranch + `"`},
		{"a branch origin names with no commit", []git.RemoteRef{{Name: "refs/heads/" + endBranch}}, nil, false, false, `origin names no commit for branch "` + endBranch + `"`},
		{"a read that failed", nil, errors.New("could not resolve host: origin"), true, true, "cannot be read"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			seedSeatBead(t, f, "")
			writeSeatOutbox(t, f.town, seatOutboxSubmission(), "")
			readDir := ""
			f.host.d.openGitFn = func(dir string) daemonGit { readDir = dir; return f.origin }
			f.origin.originRefs, f.origin.originErr = tt.refs, tt.err
			var logs strings.Builder
			f.host.d.logger = log.New(&logs, "", 0)

			reason := f.host.applySeatOutbox(endRig, endPolecat, endBead)
			if tt.wantKept != strings.HasPrefix(reason, outboxReadyReason) {
				t.Fatalf("reason = %q, want kept = %v", reason, tt.wantKept)
			}
			if !strings.Contains(logs.String(), tt.wantLog) {
				t.Errorf("log %q does not report %q", logs.String(), tt.wantLog)
			}
			issue, err := f.agentDB.Show(endBead)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(issue.Notes, land.ReadyNoteMarker) || beads.HasLabel(issue, land.LabelReadyToLand) {
				t.Fatalf("the first pass got a block or label origin did not confirm: %q %v", issue.Notes, issue.Labels)
			}
			f.origin.originRefs, f.origin.originErr = []git.RemoteRef{{Name: "refs/heads/" + endBranch, Hash: endSubmittedHead}}, nil
			if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
				t.Errorf("second pass reason = %q, want none", reason)
			}
			if issue, err = f.agentDB.Show(endBead); err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(issue.Notes, land.ReadyNoteMarker); got != tt.wantRetried {
				t.Errorf("second pass wrote a block = %v, want %v: %q", got, tt.wantRetried, issue.Notes)
			}
			if want := constants.RigBareRepoPath(filepath.Join(f.town, endRig)); readDir != want {
				t.Errorf("origin read in %q, want the rig's bare repo %q", readDir, want)
			}
		})
	}
}

// TestNoBeadAccessSeatEndAsksNoGitAboutABadBranch: a branch git would refuse
// never reaches the origin read (gt-e1sd0v).
func TestNoBeadAccessSeatEndAsksNoGitAboutABadBranch(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	asked := false
	f.host.d.openGitFn = func(string) daemonGit { asked = true; return f.origin }
	got := f.host.submissionOrigin(endRig, outbox.Result{Status: outbox.StatusDone, Submission: &outbox.Submission{
		Branch: "-c core.pager=cat", Head: "0123456789abcdef", Target: "main"}})
	if asked || got != (outbox.OriginTip{}) {
		t.Errorf("origin = %+v asked = %v, want no read for a branch git refuses", got, asked)
	}
}

// A seat's outbox says what it pushed, and the host the seat could not reach
// writes the READY TO LAND block and the ready label on the bead, so the
// landing worker finds it (gt-qk3ppr).
func TestNoBeadAccessSeatEndWritesTheReadyBlockFromTheOutbox(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	f.seedSandboxBranch()
	seedSeatBead(t, f, "")
	writeSeatOutbox(t, f.town, seatOutboxSubmission(), "")

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if !f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end did not finish a seat whose outbox it applied")
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	want := "READY TO LAND\nBranch: " + endBranch + "\nHead: 0123456789abcdef0123456789abcdef01234567\n" +
		"Target: main\nWorker: " + endPolecat + "\nSubmitted: 2026-11-16T18:40:48Z"
	if !strings.Contains(issue.Notes, want) {
		t.Errorf("bead notes = %q, want the seat's block %q", issue.Notes, want)
	}
	if !beads.HasLabel(issue, land.LabelReadyToLand) {
		t.Errorf("bead labels = %v, want %s", issue.Labels, land.LabelReadyToLand)
	}
}

// A submission brings a new head, so it faces om again: the rework and
// overseer-review labels are removed with the block, as gt done removes them
// (gt-g8t3m).
func TestNoBeadAccessSeatEndReadyBlockRetiresTheReviewLabels(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	f.seedSandboxBranch()
	seedSeatBead(t, f, "")
	if err := f.agentDB.Update(endBead, beads.UpdateOptions{
		AddLabels: []string{land.LabelRework, land.LabelOverseerReviewed},
	}); err != nil {
		t.Fatal(err)
	}
	writeSeatOutbox(t, f.town, seatOutboxSubmission(), "")

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if !f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end did not finish a seat whose outbox it applied")
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{land.LabelRework, land.LabelOverseerReviewed} {
		if beads.HasLabel(issue, label) {
			t.Errorf("bead labels = %v, want %s removed by the submission", issue.Labels, label)
		}
	}
}

// dropReadyLabelClient is the town's bead store writing the block but losing
// the label, the GH#1945 case the read-back exists for: a submission nothing
// picks up must be reported, not recorded as applied.
type dropReadyLabelClient struct {
	beads.Client
}

func (c dropReadyLabelClient) Update(id string, opts beads.UpdateOptions) error {
	opts.AddLabels = nil
	return c.Client.Update(id, opts)
}

// A ready write the store reported but did not persist keeps the seat: the
// block is written, the label is not known to be, and a submission nothing
// picks up is the failure the seat waits on (gt-qk3ppr).
func TestNoBeadAccessSeatEndKeepsTheSeatForAReadyLabelThatDidNotPersist(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	f.seedSandboxBranch()
	seedSeatBead(t, f, "")
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	f.host.openRecoveryBeads = func([]string) beads.Client {
		return dropReadyLabelClient{Client: f.agentDB}
	}
	writeSeatOutbox(t, f.town, seatOutboxSubmission(), "")

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end finished a seat whose ready label the write lost")
	}
	if !strings.Contains(logs.String(), "does not carry "+land.LabelReadyToLand+" after the write") {
		t.Errorf("log %q does not report the label the write lost", logs.String())
	}
	if !strings.Contains(logs.String(), outboxReadyReason) {
		t.Errorf("log %q does not name the ready write as the reason the seat is kept", logs.String())
	}
}

// unreadableReadyBeadClient is the town's bead store writing the block but
// failing the read-back, the case the read-back exists for.
type unreadableReadyBeadClient struct {
	beads.Client
	updated bool
}

func (c *unreadableReadyBeadClient) Update(id string, opts beads.UpdateOptions) error {
	c.updated = true
	return c.Client.Update(id, opts)
}

func (c *unreadableReadyBeadClient) Show(id string) (*beads.Issue, error) {
	if c.updated {
		return nil, errors.New("dolt unavailable")
	}
	return c.Client.Show(id)
}

// A bead the store writes and then cannot read back keeps the seat: the label
// is not known to be there, so the submission is not taken as applied and a
// later pass makes the write again (gt-qk3ppr).
func TestNoBeadAccessSeatEndKeepsTheSeatForAReadyWriteItCannotReadBack(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	f.seedSandboxBranch()
	seedSeatBead(t, f, "")
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	f.host.openRecoveryBeads = func([]string) beads.Client {
		return &unreadableReadyBeadClient{Client: f.agentDB}
	}
	writeSeatOutbox(t, f.town, seatOutboxSubmission(), "")

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end finished a seat whose ready write it could not read back")
	}
	if !strings.Contains(logs.String(), "its outbox is not applied in full") || !strings.Contains(logs.String(), "reading "+endBead+" back") {
		t.Errorf("log %q does not report the read-back that failed", logs.String())
	}
	if !strings.Contains(logs.String(), outboxReadyReason) {
		t.Errorf("log %q does not name the ready write as the reason the seat is kept", logs.String())
	}
}

// readyRefusingClient is the town's bead store refusing the ready write.
type readyRefusingClient struct {
	beads.Client
}

func (c readyRefusingClient) Update(id string, opts beads.UpdateOptions) error {
	if len(opts.AddLabels) > 0 {
		return errors.New("dolt unavailable")
	}
	return c.Client.Update(id, opts)
}

// A ready write the store refused is reported with the outbox's other failures,
// leaves the bead unlabelled, and keeps the seat: a submission recorded as
// applied but never marked ready is one nothing lands (gt-qk3ppr).
func TestNoBeadAccessSeatEndKeepsTheSeatForARefusedReadyWrite(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seedAgent()
	f.retire(intent.DesiredStop)
	f.seatDirs()
	f.seedSandboxBranch()
	seedSeatBead(t, f, "")
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	f.host.openRecoveryBeads = func([]string) beads.Client {
		return readyRefusingClient{Client: f.agentDB}
	}
	writeSeatOutbox(t, f.town, seatOutboxSubmission(), "")

	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	if f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
		t.Fatal("the seat end finished a seat whose ready write it refused")
	}
	if !strings.Contains(logs.String(), "its outbox is not applied in full") || !strings.Contains(logs.String(), "dolt unavailable") {
		t.Errorf("log %q does not report the refused ready write", logs.String())
	}
	if !strings.Contains(logs.String(), outboxReadyReason) {
		t.Errorf("log %q does not name the ready write as the reason the seat is kept", logs.String())
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if beads.HasLabel(issue, land.LabelReadyToLand) {
		t.Errorf("bead labels = %v, want no %s after a refused write", issue.Labels, land.LabelReadyToLand)
	}
}

// failOnceReadyReadClient is the town's bead store writing the ready block and
// failing the first read-back after it, then answering every later read: the
// store of a pass whose label is unknown.
type failOnceReadyReadClient struct {
	beads.Client
	wrote  bool
	failed bool
}

func (c *failOnceReadyReadClient) Update(id string, opts beads.UpdateOptions) error {
	if err := c.Client.Update(id, opts); err != nil {
		return err
	}
	c.wrote = true
	return nil
}

func (c *failOnceReadyReadClient) Show(id string) (*beads.Issue, error) {
	if c.wrote && !c.failed {
		c.failed = true
		return nil, errors.New("dolt unavailable")
	}
	return c.Client.Show(id)
}

// A seat kept because its ready write could not be read back is offered again,
// and the retry it drives writes no second block: the bead carries one READY TO
// LAND block for the submission and the label it was missing (gt-qk3ppr).
func TestNoBeadAccessSeatEndReadyRetryAppendsOneBlock(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	seedSeatBead(t, f, "")
	writeSeatOutbox(t, f.town, seatOutboxSubmission(), "")
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	failOnce := &failOnceReadyReadClient{Client: f.agentDB}
	f.host.openRecoveryBeads = func([]string) beads.Client { return failOnce }

	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); !strings.HasPrefix(reason, outboxReadyReason) {
		t.Fatalf("first pass reason = %q, want it kept for %q", reason, outboxReadyReason)
	}
	if !strings.Contains(logs.String(), "reading "+endBead+" back") {
		t.Fatalf("log %q does not report the read-back the first pass failed", logs.String())
	}
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
		t.Fatalf("retry pass kept the seat: %s", reason)
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(issue.Notes, land.ReadyNoteMarker); got != 1 {
		t.Errorf("bead notes carry %d READY TO LAND blocks, want the one the submission wrote: %q", got, issue.Notes)
	}
	if !beads.HasLabel(issue, land.LabelReadyToLand) {
		t.Errorf("bead labels = %v, want %s after the retry", issue.Labels, land.LabelReadyToLand)
	}
}

// refusedOnceReadyClient refuses the first ready write and answers every later
// one: the store of a pass whose write the bead never got.
type refusedOnceReadyClient struct {
	beads.Client
	refused bool
}

func (c *refusedOnceReadyClient) Update(id string, opts beads.UpdateOptions) error {
	if len(opts.AddLabels) > 0 && !c.refused {
		c.refused = true
		return errors.New("dolt unavailable")
	}
	return c.Client.Update(id, opts)
}

// A seat kept because the store refused the ready write is offered again, and
// the retry it drives writes the block and the label the bead never got: the
// submission is not dropped with the seat (gt-qk3ppr).
func TestNoBeadAccessSeatEndReadyRetryWritesARefusedBlock(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	seedSeatBead(t, f, "")
	writeSeatOutbox(t, f.town, seatOutboxSubmission(), "")
	f.host.d.logger = log.New(io.Discard, "", 0)
	refusedOnce := &refusedOnceReadyClient{Client: f.agentDB}
	f.host.openRecoveryBeads = func([]string) beads.Client { return refusedOnce }

	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); !strings.HasPrefix(reason, outboxReadyReason) {
		t.Fatalf("first pass reason = %q, want it kept for %q", reason, outboxReadyReason)
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(issue.Notes, land.ReadyNoteMarker) || beads.HasLabel(issue, land.LabelReadyToLand) {
		t.Fatalf("the refused first pass wrote a block or label anyway: %q %v", issue.Notes, issue.Labels)
	}
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
		t.Fatalf("retry pass kept the seat: %s", reason)
	}
	issue, err = f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(issue.Notes, land.ReadyNoteMarker); got != 1 {
		t.Errorf("bead notes carry %d READY TO LAND blocks, want the one the retry wrote: %q", got, issue.Notes)
	}
	if !beads.HasLabel(issue, land.LabelReadyToLand) {
		t.Errorf("bead labels = %v, want %s after the retry", issue.Labels, land.LabelReadyToLand)
	}
}

// orderedWritesClient refuses the first acceptance write and the first ready
// write, and records each of those writes once it succeeds, in the order made:
// the store of a first pass that leaves both pending.
type orderedWritesClient struct {
	beads.Client
	refused map[string]bool
	writes  []string
}

func (c *orderedWritesClient) Update(id string, opts beads.UpdateOptions) error {
	kind := ""
	switch {
	case opts.Acceptance != nil:
		kind = "acceptance"
	case len(opts.AddLabels) > 0:
		kind = "ready"
	default:
		return c.Client.Update(id, opts)
	}
	if !c.refused[kind] {
		c.refused[kind] = true
		return errors.New("dolt unavailable")
	}
	if err := c.Client.Update(id, opts); err != nil {
		return err
	}
	c.writes = append(c.writes, kind)
	return nil
}

// A retry that finds both the ticks and the ready label unwritten writes the
// ticks first: the landing worker reads the bead when the label lands, and a
// label on a bead with unchecked criteria sends good work back as a rework
// (gt-owflby).
func TestNoBeadAccessSeatEndRetryWritesTheTicksBeforeTheReadyBlock(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	seedSeatBead(t, f, "- [ ] the one criterion")
	result := strings.Replace(seatOutboxSubmission(), `"status":"done",`, `"status":"done","ticked_boxes":[0],`, 1)
	writeSeatOutbox(t, f.town, result, "")
	// The ready write is never refused here: the first pass holds it behind the
	// refused acceptance write and does not make it (gt-9k6vnx), so the retry
	// makes both, and the order is what this case checks.
	client := &orderedWritesClient{Client: f.agentDB, refused: map[string]bool{"ready": true}}
	f.host.openRecoveryBeads = func([]string) beads.Client { return client }

	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason == "" {
		t.Fatal("first pass did not keep the seat for the refused acceptance write")
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if beads.HasLabel(issue, land.LabelReadyToLand) || strings.Contains(issue.AcceptanceCriteria, "- [x]") {
		t.Fatalf("the refused first pass wrote labels %v or acceptance %q", issue.Labels, issue.AcceptanceCriteria)
	}
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
		t.Fatalf("retry pass kept the seat: %s", reason)
	}
	issue, err = f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if !beads.HasLabel(issue, land.LabelReadyToLand) || !strings.Contains(issue.AcceptanceCriteria, "- [x] the one criterion") {
		t.Errorf("after the retry labels = %v, acceptance = %q: want %s and the ticked box", issue.Labels, issue.AcceptanceCriteria, land.LabelReadyToLand)
	}
	if got := strings.Join(client.writes, ","); got != "acceptance,ready" {
		t.Errorf("successful writes = %q, want the ticks written before the ready label", got)
	}
}

// refusedAcceptanceClient refuses the first refusals acceptance writes and makes
// every other write, recording the acceptance and ready writes that succeed in
// the order made. orderedWritesClient refuses the first ready write as well, so
// it cannot model a retry whose ticks are refused again.
type refusedAcceptanceClient struct {
	beads.Client
	refusals int
	writes   []string
}

func (c *refusedAcceptanceClient) Update(id string, opts beads.UpdateOptions) error {
	kind := ""
	switch {
	case opts.Acceptance != nil:
		kind = "acceptance"
		if c.refusals > 0 {
			c.refusals--
			return errors.New("dolt unavailable")
		}
	case len(opts.AddLabels) > 0:
		kind = "ready"
	default:
		return c.Client.Update(id, opts)
	}
	if err := c.Client.Update(id, opts); err != nil {
		return err
	}
	c.writes = append(c.writes, kind)
	return nil
}

// A first pass whose acceptance write the store refused holds the ready label
// with the ticks unwritten, and keeps the seat: the landing worker rejects a bead
// with unchecked boxes. The next pass writes the ticks, then the label. A retry
// whose acceptance write is refused again writes no label (gt-9k6vnx).
func TestNoBeadAccessSeatEndFirstPassHoldsTheLabelWhenTheTicksFail(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		refusals int
		// retryReasons are the keep reasons of the passes after the first, each
		// a prefix of its reason; "" is a pass that keeps no seat.
		retryReasons []string
	}{
		{
			name:         "the acceptance write is refused once, and the next pass writes the ticks and then the label",
			refusals:     1,
			retryReasons: []string{""},
		},
		{
			name:         "the acceptance write is refused on the retry too, and a healthy third pass writes both",
			refusals:     2,
			retryReasons: []string{outboxApplyReason, ""},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			seedSeatBead(t, f, "- [ ] the one criterion")
			result := strings.Replace(seatOutboxSubmission(), `"status":"done",`, `"status":"done","ticked_boxes":[0],`, 1)
			writeSeatOutbox(t, f.town, result, "")
			client := &refusedAcceptanceClient{Client: f.agentDB, refusals: tt.refusals}
			f.host.openRecoveryBeads = func([]string) beads.Client { return client }

			if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); !strings.HasPrefix(reason, outboxReadyReason) {
				t.Fatalf("first pass reason = %q, want it kept for %q", reason, outboxReadyReason)
			}
			issue, err := f.agentDB.Show(endBead)
			if err != nil {
				t.Fatal(err)
			}
			if beads.HasLabel(issue, land.LabelReadyToLand) || strings.Contains(issue.Notes, land.ReadyNoteMarker) {
				t.Fatalf("first pass wrote labels %v or notes %q: want no %s label or block", issue.Labels, issue.Notes, land.LabelReadyToLand)
			}
			applied, haveApplied, err := readAppliedSeatOutbox(f.town, endRig, endPolecat)
			if err != nil || !haveApplied || applied.Ready || len(applied.Pending) != 1 || applied.Pending[0] != seatOutboxAcceptanceWrite {
				t.Fatalf("applied record = %+v (have %v, read %v): want Ready false and the acceptance write pending", applied, haveApplied, err)
			}
			for i, want := range tt.retryReasons {
				reason := f.host.applySeatOutbox(endRig, endPolecat, endBead)
				if (want == "" && reason != "") || (want != "" && !strings.HasPrefix(reason, want)) {
					t.Fatalf("pass %d reason = %q, want %q", i+2, reason, want)
				}
				issue, err = f.agentDB.Show(endBead)
				if err != nil {
					t.Fatal(err)
				}
				if got := beads.HasLabel(issue, land.LabelReadyToLand); got != (want == "") {
					t.Errorf("pass %d: ready label = %t, want %t", i+2, got, want == "")
				}
			}
			if !strings.Contains(issue.AcceptanceCriteria, "- [x] the one criterion") {
				t.Errorf("after the last pass acceptance = %q, want the ticked box", issue.AcceptanceCriteria)
			}
			if got := strings.Join(client.writes, ","); got != "acceptance,ready" {
				t.Errorf("successful writes = %q, want the ticks written before the ready label", got)
			}
		})
	}
}

// failedNoteClient refuses every note write and the first ready write: the
// store of a first pass whose note and label were both refused, and a retry
// whose note is refused again while its label is written.
type failedNoteClient struct {
	beads.Client
	readyRefused bool
}

func (c *failedNoteClient) AppendNotes(string, string) error {
	return errors.New("dolt unavailable")
}

func (c *failedNoteClient) Update(id string, opts beads.UpdateOptions) error {
	if len(opts.AddLabels) > 0 && !c.readyRefused {
		c.readyRefused = true
		return errors.New("dolt unavailable")
	}
	return c.Client.Update(id, opts)
}

// A pending write that is not the acceptance does not hold the ready step: the
// retry makes the label after the failed note, and returns the note's reason so
// the seat is kept for the note alone (gt-owflby).
func TestNoBeadAccessSeatEndRetryWritesTheReadyBlockForAFailedNote(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	seedSeatBead(t, f, "")
	writeSeatOutbox(t, f.town, seatOutboxSubmission(), "the seat's notes")
	client := &failedNoteClient{Client: f.agentDB}
	f.host.openRecoveryBeads = func([]string) beads.Client { return client }

	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason == "" {
		t.Fatal("first pass did not keep the seat for the refused writes")
	}
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); !strings.HasPrefix(reason, outboxApplyReason) {
		t.Fatalf("retry reason = %q, want the seat kept for %q", reason, outboxApplyReason)
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if !beads.HasLabel(issue, land.LabelReadyToLand) {
		t.Errorf("bead labels = %v, want %s: a failed note must not hold the ready write", issue.Labels, land.LabelReadyToLand)
	}
	if strings.Contains(issue.Notes, "the seat's notes") {
		t.Errorf("bead notes = %q, want no note the store refused", issue.Notes)
	}
}

// noteThenUnreadableBeadClient refuses the note and the ready label while refuse
// is set, and fails every Show after the first once armed.
type noteThenUnreadableBeadClient struct {
	beads.Client
	refuse bool
	armed  bool
	shown  int
}

func (c *noteThenUnreadableBeadClient) AppendNotes(id, text string) error {
	if c.refuse {
		return errors.New("dolt unavailable")
	}
	return c.Client.AppendNotes(id, text)
}

func (c *noteThenUnreadableBeadClient) Update(id string, opts beads.UpdateOptions) error {
	if c.refuse && len(opts.AddLabels) > 0 {
		return errors.New("dolt unavailable")
	}
	return c.Client.Update(id, opts)
}

func (c *noteThenUnreadableBeadClient) Show(id string) (*beads.Issue, error) {
	if c.armed {
		c.shown++
		if c.shown > 1 {
			return nil, errors.New("dolt unavailable")
		}
	}
	return c.Client.Show(id)
}

// A retry that makes its pending note and then cannot read the bead for the
// ready step records no pending note, so the note is on the bead once (gt-owflby).
func TestNoBeadAccessSeatEndRetryRecordsTheNoteBeforeAFailedReadyStep(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	seedSeatBead(t, f, "")
	writeSeatOutbox(t, f.town, seatOutboxSubmission(), "the seat's notes")
	client := &noteThenUnreadableBeadClient{Client: f.agentDB, refuse: true}
	f.host.openRecoveryBeads = func([]string) beads.Client { return client }

	f.host.applySeatOutbox(endRig, endPolecat, endBead) // refuses the note and the label
	client.refuse, client.armed = false, true
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); !strings.HasPrefix(reason, outboxNotReadReason) {
		t.Fatalf("second pass reason = %q, want the seat kept for %q", reason, outboxNotReadReason)
	}
	rec, ok, err := readAppliedSeatOutbox(f.town, endRig, endPolecat)
	if err != nil || !ok {
		t.Fatalf("applied record found = %v, err = %v; want the record the failed pass left", ok, err)
	}
	if len(rec.Pending) != 0 {
		t.Errorf("applied record pending = %v, want no pending write: the note is on the bead", rec.Pending)
	}
	client.armed = false
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
		t.Fatalf("third pass kept the seat: %s", reason)
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(issue.Notes, "the seat's notes"); got != 1 {
		t.Errorf("bead notes carry the seat's notes %d times, want once: %q", got, issue.Notes)
	}
	if !beads.HasLabel(issue, land.LabelReadyToLand) {
		t.Errorf("bead labels = %v, want %s after the healthy pass", issue.Labels, land.LabelReadyToLand)
	}
}

// unreadableBeforeReadyClient answers the outbox's own read of the bead and
// fails every later one: the store of a pass that cannot read the bead before
// the ready write.
type unreadableBeforeReadyClient struct {
	beads.Client
	shown int
}

func (c *unreadableBeforeReadyClient) Show(id string) (*beads.Issue, error) {
	c.shown++
	if c.shown > 1 {
		return nil, errors.New("dolt unavailable")
	}
	return c.Client.Show(id)
}

// A bead the store cannot read before the ready write gets no block: the store
// refuses rather than appending a block it could not check, and the seat is
// kept for a later pass to make the write (gt-qk3ppr).
func TestNoBeadAccessSeatEndKeepsTheSeatForABeadItCannotReadBeforeTheReadyWrite(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	seedSeatBead(t, f, "")
	writeSeatOutbox(t, f.town, seatOutboxSubmission(), "")
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	f.host.openRecoveryBeads = func([]string) beads.Client {
		return &unreadableBeforeReadyClient{Client: f.agentDB}
	}

	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); !strings.HasPrefix(reason, outboxReadyReason) {
		t.Fatalf("applySeatOutbox reason = %q, want it kept for %q", reason, outboxReadyReason)
	}
	if !strings.Contains(logs.String(), "reading "+endBead+" before the ready write") {
		t.Errorf("log %q does not report the read that failed before the write", logs.String())
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(issue.Notes, land.ReadyNoteMarker) {
		t.Errorf("bead notes = %q, want no block written through a bead the store could not read", issue.Notes)
	}
}

// A bead whose last block is this submission's, whatever stamp it carries, is
// not given a second one: the retry writes the label, not another block. A bead
// whose last block names another head is a different submission and gets this
// one (gt-qk3ppr).
func TestNoBeadAccessSeatEndReadyWriteAddsOneBlockPerSubmission(t *testing.T) {
	t.Parallel()
	submitted := land.Work{
		Branch: endBranch, Head: "0123456789abcdef0123456789abcdef01234567",
		Target: "main", Worker: endPolecat,
	}
	stamped, err := time.Parse(time.RFC3339, "2026-11-16T18:40:48Z")
	if err != nil {
		t.Fatal(err)
	}
	elsewhere := land.Work{Branch: endBranch, Head: "fedcba9876543210fedcba9876543210fedcba98", Target: "main", Worker: endPolecat}
	tests := []struct {
		name       string
		notes      string
		wantBlocks int
	}{
		{
			name:       "a block for this submission with another stamp is not repeated",
			notes:      land.FormatReadyNote(land.Work{Branch: submitted.Branch, Head: submitted.Head, Target: submitted.Target, Worker: submitted.Worker, Submitted: stamped.Add(time.Hour)}),
			wantBlocks: 1,
		},
		{
			name:       "a block that is not this submission's does not answer it",
			notes:      land.FormatReadyNote(elsewhere),
			wantBlocks: 2,
		},
		{
			name:       "a bead with no block gets this one",
			wantBlocks: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			seedSeatBead(t, f, "")
			if tt.notes != "" {
				if err := f.agentDB.AppendNotes(endBead, tt.notes); err != nil {
					t.Fatal(err)
				}
			}
			store := &seatOutboxStore{bd: f.agentDB}
			note := land.FormatReadyNote(land.Work{Branch: submitted.Branch, Head: submitted.Head, Target: submitted.Target, Worker: submitted.Worker, Submitted: stamped})
			if err := store.MarkReadyToLand(endBead, note); err != nil {
				t.Fatalf("MarkReadyToLand() error = %v, want nil", err)
			}
			issue, err := f.agentDB.Show(endBead)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(issue.Notes, land.ReadyNoteMarker); got != tt.wantBlocks {
				t.Errorf("bead notes carry %d READY TO LAND blocks, want %d: %q", got, tt.wantBlocks, issue.Notes)
			}
			if !beads.HasLabel(issue, land.LabelReadyToLand) {
				t.Errorf("bead labels = %v, want %s", issue.Labels, land.LabelReadyToLand)
			}
		})
	}
}

// A note the store cannot read as a READY TO LAND block is refused with nothing
// written: a block it cannot check against the bead's own is one it must not
// append (gt-qk3ppr).
func TestNoBeadAccessSeatEndRefusesAReadyNoteItCannotRead(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	seedSeatBead(t, f, "")
	store := &seatOutboxStore{bd: f.agentDB}
	err := store.MarkReadyToLand(endBead, land.ReadyNoteMarker+"\nBranch: "+endBranch)
	if err == nil || !strings.Contains(err.Error(), land.ReadyNoteMarker) {
		t.Fatalf("MarkReadyToLand() error = %v, want it to name a block it cannot read", err)
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(issue.Notes, land.ReadyNoteMarker) || beads.HasLabel(issue, land.LabelReadyToLand) {
		t.Errorf("the refused note was written anyway: %q %v", issue.Notes, issue.Labels)
	}
}

// readyStampAt is the rig's ready stamp in town, or the zero time when none was written.
func readyStampAt(t *testing.T, town string) time.Time {
	t.Helper()
	stamp, err := land.ReadyStamp(town, endRig)
	if err != nil {
		t.Fatalf("reading the ready stamp: %v", err)
	}
	return stamp
}

// The applied submission touches the rig's ready stamp, so an idle landing
// worker lists the bead on its next pass.
func TestSeatReadyStampAppliedSubmissionTouchesTheStamp(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	seedSeatBead(t, f, "")
	writeSeatOutbox(t, f.town, seatOutboxSubmission(), "")

	before := time.Now()
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
		t.Fatalf("applySeatOutbox reason = %q, want none", reason)
	}
	if stamp := readyStampAt(t, f.town); stamp.Before(before.Truncate(time.Second)) {
		t.Errorf("ready stamp = %v, want it written at or after %v", stamp, before)
	}
}

// The retry through finishSeatOutbox touches the stamp too: the first pass,
// whose label was refused, leaves none.
func TestSeatReadyStampRetryTouchesTheStamp(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	seedSeatBead(t, f, "")
	writeSeatOutbox(t, f.town, seatOutboxSubmission(), "")
	f.host.d.logger = log.New(io.Discard, "", 0)
	f.host.openRecoveryBeads = func([]string) beads.Client { return readyRefusingClient{Client: f.agentDB} }

	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); !strings.HasPrefix(reason, outboxReadyReason) {
		t.Fatalf("first pass reason = %q, want it kept for %q", reason, outboxReadyReason)
	}
	if stamp := readyStampAt(t, f.town); !stamp.IsZero() {
		t.Fatalf("ready stamp = %v after the refused first pass, want none", stamp)
	}

	f.host.openRecoveryBeads = func([]string) beads.Client { return f.agentDB }
	before := time.Now()
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
		t.Fatalf("retry pass reason = %q, want none", reason)
	}
	if stamp := readyStampAt(t, f.town); stamp.Before(before.Truncate(time.Second)) {
		t.Errorf("ready stamp = %v, want it written at or after %v", stamp, before)
	}
}

// A head origin refuses writes no block and touches no stamp.
func TestSeatReadyStampRefusedHeadLeavesNoStamp(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	seedSeatBead(t, f, "")
	writeSeatOutbox(t, f.town, seatOutboxSubmission(), "")
	f.host.d.logger = log.New(io.Discard, "", 0)
	f.origin.originRefs = []git.RemoteRef{{Name: "refs/heads/" + endBranch, Hash: "fedcba9876543210fedcba9876543210fedcba98"}}

	f.host.applySeatOutbox(endRig, endPolecat, endBead)
	if stamp := readyStampAt(t, f.town); !stamp.IsZero() {
		t.Errorf("ready stamp = %v, want none for a refused head", stamp)
	}
}

// A stamp that cannot be written leaves the bead labeled and keeps no seat: the
// stamp's directory is a regular file, so the touch fails and logs one line.
func TestSeatReadyStampUnwritableStampKeepsTheLabel(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	seedSeatBead(t, f, "")
	writeSeatOutbox(t, f.town, seatOutboxSubmission(), "")
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	stampPath, err := land.ReadyStampPath(f.town, endRig)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(filepath.Dir(stampPath)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Dir(stampPath), []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}

	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
		t.Fatalf("applySeatOutbox reason = %q, want none: a stamp is not the submission", reason)
	}
	issue, err := f.agentDB.Show(endBead)
	if err != nil {
		t.Fatal(err)
	}
	if !beads.HasLabel(issue, land.LabelReadyToLand) {
		t.Errorf("bead labels = %v, want %s", issue.Labels, land.LabelReadyToLand)
	}
	if got := logs.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, endRig) {
		t.Errorf("log %q, want one line naming rig %s", got, endRig)
	}
}

// TestFirstPassReadyErr (gt-ujizn3): the first pass reads the store's own ready
// failure first, then origin's failed read, then a ready write held because the
// acceptance write failed; with none of them the ready step has no error.
func TestFirstPassReadyErr(t *testing.T) {
	t.Parallel()
	ackErr := errors.New("the store refused the acceptance")
	noteErr := errors.New("the store refused the note")
	storeErr := errors.New("the store refused the ready write")
	held := &outbox.ReadyHeldError{Bead: endBead, Err: ackErr}
	sub := &outbox.Submission{Branch: endBranch, Head: endSubmittedHead, Target: "main"}
	var readErr *outbox.OriginReadError
	if err := outbox.MarkReady(nil, endBead, outbox.Seat{}, outbox.Result{Status: outbox.StatusDone, Submission: sub}, outbox.OriginTip{Err: errors.New("origin unreachable")}); !errors.As(err, &readErr) {
		t.Fatalf("MarkReady() for an unreadable origin = %v, want an *outbox.OriginReadError", err)
	}
	tests := []struct {
		name     string
		applyErr error
		storeErr error
		want     error
	}{
		{"a held ready write joined with a note error", errors.Join(held, noteErr), nil, held},
		{"a failed origin read", errors.Join(readErr, noteErr), nil, readErr},
		{"the store's own ready error wins over both", errors.Join(held, readErr), storeErr, storeErr},
		{"no ready error in any", noteErr, nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := firstPassReadyErr(tt.applyErr, tt.storeErr)
			if !errors.Is(got, tt.want) || (got == nil) != (tt.want == nil) {
				t.Fatalf("firstPassReadyErr() = %v, want %v", got, tt.want)
			}
			var gotHeld *outbox.ReadyHeldError
			var gotRead *outbox.OriginReadError
			if errors.As(got, &gotHeld) != (tt.want == held) || errors.As(got, &gotRead) != (tt.want == readErr) {
				t.Errorf("firstPassReadyErr() = %v, want the held error only for %v and the read error only for %v", got, tt.want == held, tt.want == readErr)
			}
			if tt.want == held {
				want := "outbox: mark " + endBead + " ready to land: held, the acceptance write failed: " + ackErr.Error()
				if got.Error() != want || errors.Unwrap(got) != ackErr {
					t.Errorf("held error = %q (unwrap %v), want %q (unwrap %v)", got, errors.Unwrap(got), want, ackErr)
				}
			}
		})
	}
}
