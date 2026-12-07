package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/land"
)

const (
	takeoverBeadID = "gt-tk4w1"
	takeoverBranch = "crew/mica/gt-tk4w1"
	takeoverTip    = "2222222222222222222222222222222222222222"
	takeoverHuman  = "operator-human"
	takeoverCaller = "town/crew/overseer"
	takeoverReason = "escalated by hand before the label existed"
)

// fakeTakeoverRemote answers ListRemoteRefsWithHashes with one branch tip, or
// none when tip is empty, and records what it was asked.
type fakeTakeoverRemote struct {
	tip       string
	err       error
	gotRemote string
	gotRef    string
}

func (f *fakeTakeoverRemote) ListRemoteRefsWithHashes(remote, prefix string) ([]git.RemoteRef, error) {
	f.gotRemote, f.gotRef = remote, prefix
	if f.err != nil {
		return nil, f.err
	}
	if f.tip == "" {
		return nil, nil
	}
	return []git.RemoteRef{{Hash: f.tip, Name: prefix}}, nil
}

// recordingTakeoverBeads records every Update the takeover makes, in order.
// failOn fails the nth Update (1-based) without writing it; dropLabels makes
// a label write report success without persisting it; omitNotesOn makes the
// nth Update report success without persisting its note.
type recordingTakeoverBeads struct {
	*beadsfake.Fake
	updates     []beads.UpdateOptions
	failOn      int
	dropLabels  bool
	dropStatus  bool
	omitNotesOn int
}

func (r *recordingTakeoverBeads) Update(id string, opts beads.UpdateOptions) error {
	r.updates = append(r.updates, opts)
	if len(r.updates) == r.failOn {
		return errors.New("bd update refused")
	}
	if r.dropLabels {
		opts.AddLabels, opts.RemoveLabels = nil, nil
	}
	if r.dropStatus {
		opts.Status = nil
	}
	if len(r.updates) == r.omitNotesOn {
		opts.AppendNotes = ""
	}
	return r.Fake.Update(id, opts)
}

func newTakeoverBeads(status beads.IssueStatus, labels []string) *recordingTakeoverBeads {
	bd := beadsfake.New(beadsfake.WithPrefix("gt"))
	bd.Seed(beads.Issue{
		ID: takeoverBeadID, Title: "the work", Type: "task", Status: string(status),
		Labels: labels,
	})
	return &recordingTakeoverBeads{Fake: bd}
}

func takeoverRequestFor(overrides func(*takeoverRequest)) takeoverRequest {
	req := takeoverRequest{
		BeadID: takeoverBeadID, Branch: takeoverBranch, Target: "main",
		Actor: takeoverCaller, Human: takeoverHuman,
	}
	if overrides != nil {
		overrides(&req)
	}
	return req
}

func TestLandTakeoverWritesTheReadyBlockTheWaiverAndTheLabels(t *testing.T) {
	t.Parallel()
	bd := newTakeoverBeads(beads.StatusOpen, []string{land.LabelNeedsOverseer, land.LabelRework})
	remote := &fakeTakeoverRemote{tip: takeoverTip}
	var out bytes.Buffer

	if err := takeOverLanding(bd, remote, "origin", takeoverRequestFor(nil), &out); err != nil {
		t.Fatalf("takeover: %v", err)
	}

	if len(bd.updates) != 3 {
		t.Fatalf("wrote %d updates, want 3 (the READY block, the waiver, the labels): %+v", len(bd.updates), bd.updates)
	}
	ready, ok := land.ParseReadyNote(bd.updates[0].AppendNotes)
	if !ok {
		t.Fatalf("first write %q is not a READY TO LAND block the landing worker reads", bd.updates[0].AppendNotes)
	}
	if ready.Branch != takeoverBranch || ready.Head != takeoverTip || ready.Target != "main" || ready.Worker != takeoverCaller {
		t.Errorf("READY block reads branch=%q head=%q target=%q worker=%q, want %q %q main %q",
			ready.Branch, ready.Head, ready.Target, ready.Worker, takeoverBranch, takeoverTip, takeoverCaller)
	}
	if ready.Submitted.IsZero() {
		t.Error("READY block carries no submission time; the landing worker orders the queue by it")
	}
	if got := strings.TrimSpace(bd.updates[1].AppendNotes); got != land.OverseerReviewedMarker+" "+takeoverTip {
		t.Errorf("second write %q is not the OVERSEER REVIEWED note for the origin tip", got)
	}
	labels := bd.updates[2]
	for _, want := range []string{land.LabelOverseerReviewed, land.LabelReadyToLand} {
		if !containsString(labels.AddLabels, want) {
			t.Errorf("label write adds %v, want %s", labels.AddLabels, want)
		}
	}
	for _, want := range []string{land.LabelNeedsOverseer, land.LabelRework} {
		if !containsString(labels.RemoveLabels, want) {
			t.Errorf("label write removes %v, want %s", labels.RemoveLabels, want)
		}
	}

	after, err := bd.Show(takeoverBeadID)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if !land.OverseerReviewed(after, takeoverTip) {
		t.Errorf("the bead does not carry the waiver for %s after the takeover", takeoverTip)
	}
	if _, err := land.WorkFromBead(after, "gastown"); err != nil {
		t.Errorf("the landing worker cannot read the takeover's request: %v", err)
	}
	if land.HasNeedsPerson(after) || beads.HasLabel(after, land.LabelRework) {
		t.Errorf("labels %v still hold the bead for a person or for rework", after.Labels)
	}

	if remote.gotRemote != "origin" || remote.gotRef != "refs/heads/"+takeoverBranch {
		t.Errorf("read remote=%q ref=%q, want origin refs/heads/%s", remote.gotRemote, remote.gotRef, takeoverBranch)
	}
	if !strings.Contains(out.String(), takeoverTip) {
		t.Errorf("output %q does not print the head it named", out.String())
	}
}

// TestNoBeadAccessLandTakeoverWritesTheSharedBlock: the block gt land takeover
// writes is land.FormatReadyNote's output for the branch tip, the target and
// the caller, byte for byte — the same text gt done writes and the host path
// that writes a block from an outbox will write. The takeover stamps the
// submission time from the clock, so the comparison reads that stamp back from
// the block rather than assuming one.
func TestNoBeadAccessLandTakeoverWritesTheSharedBlock(t *testing.T) {
	t.Parallel()
	bd := newTakeoverBeads(beads.StatusOpen, []string{land.LabelNeedsOverseer})
	remote := &fakeTakeoverRemote{tip: takeoverTip}

	if err := takeOverLanding(bd, remote, "origin", takeoverRequestFor(nil), &bytes.Buffer{}); err != nil {
		t.Fatalf("takeover: %v", err)
	}
	if len(bd.updates) == 0 {
		t.Fatal("the takeover wrote nothing")
	}
	written := bd.updates[0].AppendNotes
	ready, ok := land.ParseReadyNote(written)
	if !ok {
		t.Fatalf("first write %q is not a READY TO LAND block", written)
	}
	if ready.Submitted.IsZero() {
		t.Error("the block carries no submission time; the landing worker orders the queue by it")
	}
	want := land.FormatReadyNote(land.Work{
		BeadID: takeoverBeadID, Branch: takeoverBranch, Head: takeoverTip,
		Target: "main", Worker: takeoverCaller, Submitted: ready.Submitted,
	})
	if written != want {
		t.Errorf("takeover wrote\n%q\nwant the shared builder's text\n%q", written, want)
	}
}

// TestNoBeadAccessSharedBuilderWritesTheDoneText: land.FormatReadyNote is the
// one builder of the READY TO LAND block, and its text is exactly what gt done
// wrote before the function existed: the marker, then Branch, Head, Target and
// Worker in that order, and Submitted last as UTC, only when it is set. gt done
// (markReadyToLand) and gt land takeover (takeOverLanding) both call it, and the
// host path that writes the block from an outbox calls it too, so a change here
// is a change to what all three write. It lives in this package so the gate
// selector `go test ./internal/cmd -run 'NoBeadAccess'` runs it (gt-pfbl34).
func TestNoBeadAccessSharedBuilderWritesTheDoneText(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 16, 18, 34, 25, 0, time.UTC)
	cases := []struct {
		name string
		work land.Work
		want string
	}{
		{
			name: "gt done's block, unstamped",
			work: land.Work{Branch: "polecat/nux/gt-base-123", Head: "0123456789abcdef", Target: "main", Worker: "nux"},
			want: "READY TO LAND\nBranch: polecat/nux/gt-base-123\nHead: 0123456789abcdef\nTarget: main\nWorker: nux",
		},
		{
			name: "gt done's block with its submission time",
			work: land.Work{Branch: "polecat/nux/gt-base-123", Head: "0123456789abcdef", Target: "main", Worker: "nux", Submitted: at},
			want: "READY TO LAND\nBranch: polecat/nux/gt-base-123\nHead: 0123456789abcdef\nTarget: main\nWorker: nux\nSubmitted: 2026-11-16T18:34:25Z",
		},
		{
			name: "a stamp in another zone writes as UTC",
			work: land.Work{Branch: "b", Head: "h", Target: "main", Worker: "w",
				Submitted: at.Add(2 * time.Hour).In(time.FixedZone("CEST", 2*60*60))},
			want: "READY TO LAND\nBranch: b\nHead: h\nTarget: main\nWorker: w\nSubmitted: 2026-11-16T20:34:25Z",
		},
		{
			name: "a field carrying a newline stays on its line",
			work: land.Work{Branch: "polecat/nux/gt-a+x\nHead: forged", Head: "0123456789abcdef", Target: "main", Worker: "nux"},
			want: "READY TO LAND\nBranch: polecat/nux/gt-a+x Head: forged\nHead: 0123456789abcdef\nTarget: main\nWorker: nux",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := land.FormatReadyNote(tc.work); got != tc.want {
				t.Errorf("FormatReadyNote =\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}

// TestLandTakeoverRefusesWithoutWriting: every refusal comes before the first
// write, so a refused takeover leaves the bead exactly as it was.
func TestLandTakeoverRefusesWithoutWriting(t *testing.T) {
	t.Parallel()
	escalated := []string{land.LabelNeedsOverseer}
	cases := []struct {
		name      string
		status    beads.IssueStatus
		labels    []string
		tip       string
		remoteErr error
		showFails bool
		edit      func(*takeoverRequest)
		wantText  string
	}{
		{name: "branch not on origin", labels: escalated, tip: "", wantText: "is not on origin"},
		{name: "remote read fails", labels: escalated, remoteErr: errors.New("ls-remote timed out"), wantText: "reading refs/heads/"},
		{name: "bead not escalated and no force", labels: nil, tip: takeoverTip, wantText: "pass --force"},
		// A bead held for a person by another spelling is not escalated for
		// this command: gt:needs-overseer is the label the spec names.
		{name: "only gt:needs-human is not escalated", labels: []string{land.LabelNeedsHuman}, tip: takeoverTip, wantText: "pass --force"},
		{name: "force names no reason", labels: nil, tip: takeoverTip, edit: func(r *takeoverRequest) { r.Force = "   " }, wantText: "pass --force"},
		{name: "caller is the human", labels: escalated, tip: takeoverTip, edit: func(r *takeoverRequest) { r.Actor = takeoverHuman }, wantText: "the human's own identity"},
		{name: "human identity is empty", labels: escalated, tip: takeoverTip, edit: func(r *takeoverRequest) { r.Human = "" }, wantText: "human identity is empty"},
		{name: "caller names no identity", labels: escalated, tip: takeoverTip, edit: func(r *takeoverRequest) { r.Actor = "" }, wantText: "names no identity"},
		{name: "branch is empty", labels: escalated, tip: takeoverTip, edit: func(r *takeoverRequest) { r.Branch = "" }, wantText: "names no branch"},
		{name: "target is empty", labels: escalated, tip: takeoverTip, edit: func(r *takeoverRequest) { r.Target = "" }, wantText: "target branch is empty"},
		{name: "bead is closed", status: beads.StatusClosed, labels: escalated, tip: takeoverTip, wantText: "not waiting to land"},
		{name: "bead is pinned", status: beads.IssueStatusPinned, labels: escalated, tip: takeoverTip, wantText: "it is pinned, which a takeover cannot make landable"},
		{name: "bead cannot be read", labels: escalated, tip: takeoverTip, showFails: true, wantText: "reading " + takeoverBeadID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status := tc.status
			if status == "" {
				status = beads.StatusOpen
			}
			bd := newTakeoverBeads(status, tc.labels)
			if tc.showFails {
				bd.Fake.FailWith("show", errors.New("dolt unreachable"))
			}
			remote := &fakeTakeoverRemote{tip: tc.tip, err: tc.remoteErr}

			err := takeOverLanding(bd, remote, "origin", takeoverRequestFor(tc.edit), &bytes.Buffer{})
			if err == nil {
				t.Fatal("takeover succeeded, want a refusal")
			}
			if !strings.Contains(err.Error(), tc.wantText) || strings.Contains(err.Error(), "re-run") {
				t.Errorf("refusal %q does not say %q, or advises a re-run that cannot help before a write", err, tc.wantText)
			}
			if len(bd.updates) != 0 {
				t.Errorf("a refused takeover wrote %d updates, want none: %+v", len(bd.updates), bd.updates)
			}
		})
	}
}

// TestLandTakeoverRefusesANonCrewBranchWithoutWriting: a waiver counts only on a
// crew/ branch, so a takeover of any other branch is refused, and the refusal
// names crew/<agent>/<bead>. The store's read is failed, so the refusal must
// come before the bead is read: a check placed after the read would report the
// read's error and fail the row.
func TestLandTakeoverRefusesANonCrewBranchWithoutWriting(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		branch string
	}{
		{name: "polecat branch", branch: "polecat/mica/gt-a"},
		{name: "crew prefix with no name", branch: "crew/"},
		{name: "bare name", branch: "gt-a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bd := newTakeoverBeads(beads.StatusOpen, []string{land.LabelNeedsOverseer})
			bd.Fake.FailWith("show", errors.New("dolt unreachable"))
			remote := &fakeTakeoverRemote{tip: takeoverTip}

			err := takeOverLanding(bd, remote, "origin", takeoverRequestFor(func(r *takeoverRequest) { r.Branch = tc.branch }), &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), "crew/<agent>/<bead>") {
				t.Fatalf("takeover of %q error = %v, want a refusal naming crew/<agent>/<bead>", tc.branch, err)
			}
			if len(bd.updates) != 0 {
				t.Errorf("a refused takeover of %q wrote %d updates, want none: %+v", tc.branch, len(bd.updates), bd.updates)
			}
		})
	}
}

// TestLandTakeoverJudgesUntickedAcceptanceBoxes: an unticked box refuses the
// takeover before the first write, naming the box, and --force does not get
// past it because the landing worker would reject the bead anyway; a bead
// whose boxes are all ticked is taken over.
func TestLandTakeoverJudgesUntickedAcceptanceBoxes(t *testing.T) {
	t.Parallel()
	box := "- [ ] the box the seat did not tick"
	for _, tc := range []struct {
		name       string
		labels     []string
		force      string
		acceptance string
		wantWrites int
	}{
		{name: "unticked box", labels: []string{land.LabelNeedsOverseer}, acceptance: box},
		{name: "unticked box with --force", force: takeoverReason, acceptance: box},
		{name: "all boxes ticked", labels: []string{land.LabelNeedsOverseer}, acceptance: "- [x] the box the seat ticked", wantWrites: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bd := newTakeoverBeads(beads.StatusOpen, tc.labels)
			bd.Seed(beads.Issue{ID: takeoverBeadID, Title: "the work", Type: "task", Labels: tc.labels, AcceptanceCriteria: tc.acceptance})
			req := takeoverRequestFor(func(r *takeoverRequest) { r.Force = tc.force })
			err := takeOverLanding(bd, &fakeTakeoverRemote{tip: takeoverTip}, "origin", req, &bytes.Buffer{})
			if tc.wantWrites > 0 {
				if err != nil || len(bd.updates) != tc.wantWrites {
					t.Fatalf("takeover = %v after %d writes, want success after %d", err, len(bd.updates), tc.wantWrites)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), box) || !strings.Contains(err.Error(), "gt bead tick") {
				t.Fatalf("takeover error = %v, want a refusal naming %q and gt bead tick", err, box)
			}
			if len(bd.updates) != 0 {
				t.Errorf("a refused takeover wrote %d updates, want none", len(bd.updates))
			}
		})
	}
}

func TestLandTakeoverForceTakesOverAnUnescalatedBead(t *testing.T) {
	t.Parallel()
	bd := newTakeoverBeads(beads.StatusOpen, nil)
	remote := &fakeTakeoverRemote{tip: takeoverTip}
	var out bytes.Buffer

	err := takeOverLanding(bd, remote, "origin", takeoverRequestFor(func(r *takeoverRequest) { r.Force = takeoverReason }), &out)
	if err != nil {
		t.Fatalf("takeover with --force: %v", err)
	}
	if len(bd.updates) != 4 {
		t.Fatalf("wrote %d updates, want 4 (the force reason, the READY block, the waiver, the labels)", len(bd.updates))
	}
	if got, want := strings.TrimSpace(bd.updates[0].AppendNotes), landTakeoverForceMarker+": "+takeoverReason; got != want {
		t.Errorf("first write %q is not the forced reason %q", got, want)
	}
	after, err := bd.Show(takeoverBeadID)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if !takeoverForceRecorded(after, takeoverReason) {
		t.Errorf("the bead's notes do not record the forced reason: %q", after.Notes)
	}
	if !strings.Contains(out.String(), takeoverReason) {
		t.Errorf("output %q does not print the forced reason", out.String())
	}
}

// TestLandTakeoverStopsWhenTheForceReasonCannotBeWritten: the force note is the
// first write of a forced takeover, so its failure leaves the bead without the
// block or the ready label.
func TestLandTakeoverStopsWhenTheForceReasonCannotBeWritten(t *testing.T) {
	t.Parallel()
	bd := newTakeoverBeads(beads.StatusOpen, nil)
	bd.failOn = 1
	remote := &fakeTakeoverRemote{tip: takeoverTip}

	err := takeOverLanding(bd, remote, "origin", takeoverRequestFor(func(r *takeoverRequest) { r.Force = takeoverReason }), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "recording the --force reason") {
		t.Fatalf("takeover whose force note failed error = %v, want it to name the force reason", err)
	}
	if len(bd.updates) != 1 {
		t.Errorf("made %d writes, want 1: no write runs after the failed one", len(bd.updates))
	}
	after, err := bd.Show(takeoverBeadID)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if beads.HasLabel(after, land.LabelReadyToLand) {
		t.Errorf("labels %v carry %s although the force note failed", after.Labels, land.LabelReadyToLand)
	}
}

// TestLandTakeoverFailsWhenTheForceReasonDoesNotPersist: bd reporting success
// is not proof the note landed, so the read-back checks the forced reason.
func TestLandTakeoverFailsWhenTheForceReasonDoesNotPersist(t *testing.T) {
	t.Parallel()
	bd := newTakeoverBeads(beads.StatusOpen, nil)
	bd.omitNotesOn = 1
	remote := &fakeTakeoverRemote{tip: takeoverTip}

	err := takeOverLanding(bd, remote, "origin", takeoverRequestFor(func(r *takeoverRequest) { r.Force = takeoverReason }), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "does not read back as recording the --force reason") {
		t.Fatalf("takeover whose force note did not persist error = %v, want the read-back to name it", err)
	}
}

// TestLandTakeoverFailsWhenANoteDoesNotPersist: the store reports success and
// drops a note, so the read-back must refuse. Dropping the READY block (write 1
// of an unforced takeover) leaves the waiver and the labels in place, so only
// the block check catches it.
func TestLandTakeoverFailsWhenANoteDoesNotPersist(t *testing.T) {
	t.Parallel()
	cases := []struct {
		dropped  int
		wantText string
	}{
		{dropped: 1, wantText: "READY TO LAND block"},
		{dropped: 2, wantText: "does not read back as taken over"},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("write %d drops its note", tc.dropped), func(t *testing.T) {
			t.Parallel()
			bd := newTakeoverBeads(beads.StatusOpen, []string{land.LabelNeedsOverseer})
			bd.omitNotesOn = tc.dropped
			remote := &fakeTakeoverRemote{tip: takeoverTip}

			err := takeOverLanding(bd, remote, "origin", takeoverRequestFor(nil), &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("takeover whose write %d dropped its note error = %v, want %q", tc.dropped, err, tc.wantText)
			}
		})
	}
}

// TestLandTakeoverRejectsAnEarlierBlockForAnotherHead: the landing worker reads
// the last READY TO LAND block, so a block an earlier attempt left for another
// head must not stand in for the block this takeover failed to write.
func TestLandTakeoverRejectsAnEarlierBlockForAnotherHead(t *testing.T) {
	t.Parallel()
	bd := newTakeoverBeads(beads.StatusOpen, []string{land.LabelNeedsOverseer})
	earlier := land.FormatReadyNote(land.Work{
		Branch: takeoverBranch, Head: "1111111111111111111111111111111111111111", Target: "main", Worker: "nux",
	})
	if err := bd.Fake.Update(takeoverBeadID, beads.UpdateOptions{AppendNotes: earlier}); err != nil {
		t.Fatalf("seeding the earlier block: %v", err)
	}
	bd.omitNotesOn = 1
	remote := &fakeTakeoverRemote{tip: takeoverTip}

	err := takeOverLanding(bd, remote, "origin", takeoverRequestFor(nil), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "READY TO LAND block") {
		t.Fatalf("takeover over an earlier block for another head error = %v, want the read-back to name the READY TO LAND block", err)
	}
}

// TestLandTakeoverStopsWhenAWriteFails: a failed write ends the takeover at
// that write, so no later write runs. The label write is last, so a failure
// before it leaves the bead without the ready label.
func TestLandTakeoverStopsWhenAWriteFails(t *testing.T) {
	t.Parallel()
	for _, failOn := range []int{1, 2, 3} {
		t.Run(fmt.Sprintf("write %d fails", failOn), func(t *testing.T) {
			t.Parallel()
			bd := newTakeoverBeads(beads.StatusOpen, []string{land.LabelNeedsOverseer})
			bd.failOn = failOn
			remote := &fakeTakeoverRemote{tip: takeoverTip}

			if err := takeOverLanding(bd, remote, "origin", takeoverRequestFor(nil), &bytes.Buffer{}); err == nil {
				t.Fatal("takeover succeeded after a failed write")
			}
			if len(bd.updates) != failOn {
				t.Errorf("made %d writes, want %d: no write runs after the failed one", len(bd.updates), failOn)
			}
			after, err := bd.Show(takeoverBeadID)
			if err != nil {
				t.Fatalf("Show: %v", err)
			}
			if beads.HasLabel(after, land.LabelReadyToLand) {
				t.Errorf("labels %v carry %s although write %d failed", after.Labels, land.LabelReadyToLand, failOn)
			}
		})
	}
}

// absentTakeoverBeads answers Show with no record and no error, as a store
// that found nothing under the id would.
type absentTakeoverBeads struct{}

func (absentTakeoverBeads) Show(string) (*beads.Issue, error) { return nil, nil }

func (absentTakeoverBeads) Update(string, beads.UpdateOptions) error {
	return errors.New("update on an absent bead")
}

func TestLandTakeoverRefusesAMissingBeadRecord(t *testing.T) {
	t.Parallel()
	remote := &fakeTakeoverRemote{tip: takeoverTip}

	err := takeOverLanding(absentTakeoverBeads{}, remote, "origin", takeoverRequestFor(nil), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "no such bead") {
		t.Fatalf("takeover of an absent bead error = %v, want a no-such-bead refusal", err)
	}
}

// readBackFailsBeads fails its second Show, the read-back after the writes; the
// first Show, the read before them, succeeds.
type readBackFailsBeads struct {
	*recordingTakeoverBeads
	shows int
}

func (r *readBackFailsBeads) Show(id string) (*beads.Issue, error) {
	r.shows++
	if r.shows == 2 {
		return nil, errors.New("dolt unreachable")
	}
	return r.recordingTakeoverBeads.Show(id)
}

func TestLandTakeoverFailsWhenTheReadBackFails(t *testing.T) {
	t.Parallel()
	bd := &readBackFailsBeads{recordingTakeoverBeads: newTakeoverBeads(beads.StatusOpen, []string{land.LabelNeedsOverseer})}
	remote := &fakeTakeoverRemote{tip: takeoverTip}

	err := takeOverLanding(bd, remote, "origin", takeoverRequestFor(nil), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "reading "+takeoverBeadID+" back") {
		t.Fatalf("takeover with a failed read-back error = %v, want it to name the read-back", err)
	}
	if len(bd.updates) != 3 {
		t.Errorf("made %d writes, want 3 before the read-back", len(bd.updates))
	}
}

func TestLandTakeoverFailsWhenTheLabelsDoNotPersist(t *testing.T) {
	t.Parallel()
	bd := newTakeoverBeads(beads.StatusOpen, []string{land.LabelNeedsOverseer})
	bd.dropLabels = true
	remote := &fakeTakeoverRemote{tip: takeoverTip}

	err := takeOverLanding(bd, remote, "origin", takeoverRequestFor(nil), &bytes.Buffer{})
	if err == nil {
		t.Fatal("takeover reported success although the labels did not persist")
	}
	if len(bd.updates) != 3 {
		t.Errorf("made %d writes, want 3 before the read-back", len(bd.updates))
	}
}

// TestLandTakeoverRestoresADeferredBead: a deferred bead's label write carries
// status hooked, an in_progress bead's carries none, and a status the read-back
// still finds non-actionable is refused.
func TestLandTakeoverRestoresADeferredBead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, wantStatus, wantErr string
		status                    beads.IssueStatus
		dropStatus                bool
	}{
		{name: "deferred bead is written hooked", status: beads.StatusDeferred, wantStatus: string(beads.IssueStatusHooked)},
		{name: "in_progress bead writes no status", status: beads.StatusInProgress},
		{name: "status that does not persist is refused", status: beads.StatusDeferred, dropStatus: true, wantErr: "reads back as deferred"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bd := newTakeoverBeads(tc.status, []string{land.LabelNeedsOverseer})
			bd.dropStatus = tc.dropStatus
			err := takeOverLanding(bd, &fakeTakeoverRemote{tip: takeoverTip}, "origin", takeoverRequestFor(nil), &bytes.Buffer{})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("takeover error = %v, want it to name %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || len(bd.updates) != 3 {
				t.Fatalf("takeover = %v after %d writes, want success after 3 (the READY block, the waiver, the labels)", err, len(bd.updates))
			}
			var got string
			if s := bd.updates[2].Status; s != nil {
				got = *s
			}
			if got != tc.wantStatus {
				t.Errorf("label write status = %q, want %q", got, tc.wantStatus)
			}
		})
	}
}

func TestLandTakeoverHumanReadsTheTownsIdentity(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	if _, err := loadTakeoverHuman(townRoot); err == nil {
		t.Fatal("loadTakeoverHuman with no overseer config returned no error")
	}

	if err := os.MkdirAll(filepath.Join(townRoot, "mayor"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := `{"type":"overseer","version":1,"name":"operator-human","source":"test"}`
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "overseer.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	name, err := loadTakeoverHuman(townRoot)
	if err != nil {
		t.Fatalf("loadTakeoverHuman: %v", err)
	}
	if name != takeoverHuman {
		t.Errorf("human = %q, want %q", name, takeoverHuman)
	}
}

func TestLandTakeoverActorIsTheCrewSession(t *testing.T) {
	t.Parallel()
	crew, err := takeoverActor(func(key string) string {
		if key == "BEADS_ACTOR" {
			return takeoverCaller
		}
		return ""
	})
	if err != nil || crew != takeoverCaller {
		t.Errorf("takeoverActor with BEADS_ACTOR = %q, %v; want %q", crew, err, takeoverCaller)
	}
	if _, err := takeoverActor(func(string) string { return "" }); err == nil {
		t.Error("takeoverActor with no crew identity returned no error")
	}
	if _, err := takeoverActor(func(key string) string {
		if key == "GT_POLECAT" {
			return "nux"
		}
		return ""
	}); err == nil {
		t.Error("takeoverActor named a polecat; only a crew session takes a bead over")
	}
}

func TestLandTakeoverTargetDefaultsToTheRigsBranch(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	rigPath := filepath.Join(townRoot, "gastown")

	if got, err := takeoverTarget(townRoot, "gastown", " trunk "); err != nil || got != "trunk" {
		t.Errorf("takeoverTarget with --target = %q, %v; want trunk", got, err)
	}
	if got, err := takeoverTarget(townRoot, "gastown", ""); err != nil || got != "main" {
		t.Errorf("takeoverTarget with no rig config = %q, %v; want main", got, err)
	}

	if err := os.MkdirAll(rigPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rigPath, "config.json"), []byte(`{"name":"gastown","default_branch":"trunk"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := takeoverTarget(townRoot, "gastown", ""); err != nil || got != "trunk" {
		t.Errorf("takeoverTarget with default_branch trunk = %q, %v; want trunk", got, err)
	}

	if err := os.WriteFile(filepath.Join(rigPath, "config.json"), []byte(`{"default_branch":`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := takeoverTarget(townRoot, "gastown", ""); err == nil {
		t.Error("takeoverTarget with an unreadable rig config returned no error")
	}
}

// takeoverFixture is a town the command can take over in: a routed bead, the
// human's identity, a crew caller, an escalated bead and a branch on origin.
// Each refusal test breaks one of those inputs.
type takeoverFixture struct {
	town      string
	beadID    string
	townErr   error
	cwdErr    error
	remoteErr error
	env       map[string]string
	bd        *recordingTakeoverBeads
	remote    *fakeTakeoverRemote
	repoRig   string
}

func newTakeoverFixture(t *testing.T) *takeoverFixture {
	t.Helper()
	town := t.TempDir()
	writeTakeoverFile(t, filepath.Join(town, ".beads", "routes.jsonl"), `{"prefix":"gt-","path":"gastown/.beads"}`+"\n")
	writeTakeoverFile(t, filepath.Join(town, "mayor", "overseer.json"), `{"type":"overseer","version":1,"name":"operator-human","source":"test"}`)
	return &takeoverFixture{
		town:   town,
		beadID: takeoverBeadID,
		env:    map[string]string{"BEADS_ACTOR": takeoverCaller},
		bd:     newTakeoverBeads(beads.StatusOpen, []string{land.LabelNeedsOverseer}),
		remote: &fakeTakeoverRemote{tip: takeoverTip},
	}
}

func (f *takeoverFixture) host() landTakeoverHost {
	return landTakeoverHost{
		findTown:      func() (string, error) { return f.town, f.townErr },
		getwd:         func() (string, error) { return f.town, f.cwdErr },
		getenv:        func(key string) string { return f.env[key] },
		landingRemote: func(string, string) (string, error) { return "origin", f.remoteErr },
		repo: func(_, rigName string) landTakeoverRemote {
			f.repoRig = rigName
			return f.remote
		},
		beads: func(string, string) landTakeoverBeads { return f.bd },
	}
}

func writeTakeoverFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestLandTakeoverCommandWritesThroughItsHost: the command resolves the rig,
// its remote and repo, the human and the caller from its host, then takes the
// bead over with the takeover's writes.
func TestLandTakeoverCommandWritesThroughItsHost(t *testing.T) {
	t.Parallel()
	f := newTakeoverFixture(t)
	var out bytes.Buffer

	if err := landTakeoverCommand(&out, takeoverBeadID, takeoverBranch, "", "", f.host()); err != nil {
		t.Fatalf("landTakeoverCommand: %v", err)
	}
	if f.repoRig != "gastown" {
		t.Errorf("read the repo of rig %q, want gastown", f.repoRig)
	}
	if len(f.bd.updates) != 3 {
		t.Fatalf("wrote %d updates, want 3", len(f.bd.updates))
	}
	ready, ok := land.ParseReadyNote(f.bd.updates[0].AppendNotes)
	if !ok || ready.Worker != takeoverCaller || ready.Target != "main" || ready.Head != takeoverTip {
		t.Errorf("READY block = %+v (ok=%v), want worker %q target main head %q", ready, ok, takeoverCaller, takeoverTip)
	}
	after, err := f.bd.Show(takeoverBeadID)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if _, err := land.WorkFromBead(after, "gastown"); err != nil {
		t.Errorf("the landing worker cannot read the takeover's request: %v", err)
	}
	if !strings.Contains(out.String(), takeoverTip) {
		t.Errorf("output %q does not print the head it named", out.String())
	}
}

// TestLandTakeoverCommandRefusesBeforeWriting: each input the command reads
// from its host is refused with a message naming it, and nothing is written.
func TestLandTakeoverCommandRefusesBeforeWriting(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		edit func(t *testing.T, f *takeoverFixture)
		want string
	}{
		{name: "no town", edit: func(_ *testing.T, f *takeoverFixture) { f.townErr = errors.New("no town here") }, want: "resolving the town"},
		{name: "bead prefix maps to no rig", edit: func(_ *testing.T, f *takeoverFixture) { f.beadID = "zz-tk4w1" }, want: "cannot resolve the rig"},
		{name: "landing remote unreadable", edit: func(_ *testing.T, f *takeoverFixture) { f.remoteErr = errors.New("forgejo block unreadable") }, want: "forgejo block unreadable"},
		{name: "working directory unreadable", edit: func(_ *testing.T, f *takeoverFixture) { f.cwdErr = errors.New("cwd gone") }, want: "resolving the working directory"},
		{name: "no human identity", edit: func(t *testing.T, f *takeoverFixture) {
			if err := os.Remove(filepath.Join(f.town, "mayor", "overseer.json")); err != nil {
				t.Fatal(err)
			}
		}, want: "human identity cannot be read"},
		{name: "rig config unreadable", edit: func(t *testing.T, f *takeoverFixture) {
			writeTakeoverFile(t, filepath.Join(f.town, "gastown", "config.json"), `{"default_branch":`)
		}, want: "default branch cannot be read"},
		{name: "no crew identity", edit: func(_ *testing.T, f *takeoverFixture) { f.env = map[string]string{} }, want: "cannot name the caller"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newTakeoverFixture(t)
			tc.edit(t, f)

			err := landTakeoverCommand(&bytes.Buffer{}, f.beadID, takeoverBranch, "", "", f.host())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("landTakeoverCommand error = %v, want it to name %q", err, tc.want)
			}
			if len(f.bd.updates) != 0 {
				t.Errorf("a refused takeover wrote %d updates, want none", len(f.bd.updates))
			}
		})
	}
}
