package daemon

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

// proposalSettleSpy passes each settle call through to Client and records its
// step in steps, in the order the calls run. The call of step fail returns err.
type proposalSettleSpy struct {
	beads.Client
	fail  string
	err   error
	steps []string
}

func (s *proposalSettleSpy) step(name string) error {
	s.steps = append(s.steps, name)
	if name == s.fail {
		return s.err
	}
	return nil
}

func (s *proposalSettleSpy) Show(id string) (*beads.Issue, error) {
	if err := s.step("show"); err != nil {
		return nil, err
	}
	return s.Client.Show(id)
}

func (s *proposalSettleSpy) AddCommentAs(id, author, text string) error {
	if err := s.step("comment"); err != nil {
		return err
	}
	return s.Client.AddCommentAs(id, author, text)
}

func (s *proposalSettleSpy) Update(id string, opts beads.UpdateOptions) error {
	if err := s.step("label"); err != nil {
		return err
	}
	return s.Client.Update(id, opts)
}

func (s *proposalSettleSpy) CloseWithReason(reason string, ids ...string) error {
	if err := s.step("close"); err != nil {
		return err
	}
	return s.Client.CloseWithReason(reason, ids...)
}

func TestBeadsProposalFilerSettle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const note = "Approved: ship the alpha change."

	// filePending files one proposal bead awaiting the ruling and returns its id.
	filePending := func(t *testing.T, f *beadsfake.Fake) string {
		t.Helper()
		is, err := f.Create(beads.CreateOptions{Title: "proposal: Alpha", Description: "Proposal: p-1\n\nAsk.", Labels: []string{proposalLabel, proposalNeedsLabel}})
		if err != nil {
			t.Fatal(err)
		}
		return is.ID
	}

	t.Run("settle comments, labels and closes an open bead in that order", func(t *testing.T) {
		t.Parallel()
		f := beadsfake.New()
		id := filePending(t, f)
		spy := &proposalSettleSpy{Client: f}
		if err := (beadsProposalFiler{client: spy}).settle(ctx, id, note); err != nil {
			t.Fatalf("settle error = %v; want nil", err)
		}
		if want := []string{"show", "comment", "label", "close"}; !reflect.DeepEqual(spy.steps, want) {
			t.Errorf("steps = %v; want %v", spy.steps, want)
		}
		cs, err := f.Comments(id)
		if err != nil || len(cs) != 1 || cs[0].Author != "daemon/proposals" || cs[0].Text != note {
			t.Errorf("comments = %+v, %v; want one comment by daemon/proposals with the note", cs, err)
		}
		got, err := f.Show(id)
		if err != nil {
			t.Fatal(err)
		}
		if !beads.HasLabel(got, proposalSettledLabel) || got.Status != string(beads.StatusClosed) || got.CloseReason != note {
			t.Errorf("bead = %+v; want labeled %s, closed with reason %q", *got, proposalSettledLabel, note)
		}
	})

	t.Run("settle does not close a closed bead again", func(t *testing.T) {
		t.Parallel()
		f := beadsfake.New()
		id := filePending(t, f)
		if err := f.Close(id); err != nil {
			t.Fatal(err)
		}
		spy := &proposalSettleSpy{Client: f}
		if err := (beadsProposalFiler{client: spy}).settle(ctx, id, note); err != nil {
			t.Fatalf("settle error = %v; want nil", err)
		}
		if want := []string{"show", "comment", "label"}; !reflect.DeepEqual(spy.steps, want) {
			t.Errorf("steps = %v; want %v with no close", spy.steps, want)
		}
	})

	// Each row fails one call; the steps are the calls that run, the failing one last.
	rows := []struct {
		fail  string
		steps []string
	}{
		{"show", []string{"show"}},
		{"comment", []string{"show", "comment"}},
		{"label", []string{"show", "comment", "label"}},
		{"close", []string{"show", "comment", "label", "close"}},
	}
	for _, tc := range rows {
		t.Run(tc.fail+" failing returns its wrapped error and runs no later step", func(t *testing.T) {
			t.Parallel()
			f := beadsfake.New()
			id := filePending(t, f)
			boom := errors.New("bd failed")
			spy := &proposalSettleSpy{Client: f, fail: tc.fail, err: boom}
			err := (beadsProposalFiler{client: spy}).settle(ctx, id, note)
			if !errors.Is(err, boom) || !strings.Contains(err.Error(), ": "+tc.fail+": ") {
				t.Errorf("settle error = %v; want %v wrapped with the step name %q", err, boom, tc.fail)
			}
			if !reflect.DeepEqual(spy.steps, tc.steps) {
				t.Errorf("steps = %v; want %v", spy.steps, tc.steps)
			}
		})
	}
}

func TestBeadsProposalFiler(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("fileProposal creates a bead with the two labels, priority 2, the creator and the given text, and returns its id", func(t *testing.T) {
		t.Parallel()
		f := beadsfake.New()
		id, err := beadsProposalFiler{client: f}.fileProposal(ctx, "proposal: Alpha", "Ship the alpha change.")
		is, showErr := f.Show(id)
		if err != nil || showErr != nil {
			t.Fatalf("fileProposal = %q, %v; Show error = %v", id, err, showErr)
		}
		// The fake keeps labels sorted, so needs-operator sorts before pe-proposal.
		wantLabels := []string{proposalNeedsLabel, proposalLabel}
		if is.ID != id || !reflect.DeepEqual(is.Labels, wantLabels) || is.Priority != 2 ||
			is.Title != "proposal: Alpha" || is.Description != "Ship the alpha change." || is.CreatedBy != "daemon/proposals" {
			t.Errorf("created %+v; want id %s labeled %v with priority 2, creator daemon/proposals and the given text", *is, id, wantLabels)
		}
	})

	t.Run("filedProposalIDs returns the open, closed and settled proposal ids and skips the unmarked and unlabeled beads", func(t *testing.T) {
		t.Parallel()
		f := beadsfake.New()
		create := func(desc string, labels ...string) string {
			t.Helper()
			is, err := f.Create(beads.CreateOptions{Title: "proposal: Alpha", Description: desc, Labels: labels})
			if err != nil {
				t.Fatal(err)
			}
			return is.ID
		}
		create("Proposal: p-open\n\nAsk.", proposalLabel, proposalNeedsLabel)
		closed := create("Proposal: p-closed\n\nAsk.", proposalLabel)
		create("Proposal: p-settled\n\nAsk.", proposalLabel, proposalSettledLabel)
		create("Notes first.\nProposal: p-late\n\nAsk.", proposalLabel)
		create("Proposal: p-unlabeled\n\nAsk.")
		if err := f.Close(closed); err != nil {
			t.Fatal(err)
		}

		got, err := beadsProposalFiler{client: f}.filedProposalIDs(ctx)
		if want := map[string]bool{"p-open": true, "p-closed": true, "p-settled": true}; err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("filedProposalIDs = %v, %v; want %v, nil (the late and unlabeled beads left out)", got, err, want)
		}
	})

	t.Run("a failed list returns its error and a nil map from filedProposalIDs", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("bd failed")
		got, err := beadsProposalFiler{client: failingClient{err: boom}}.filedProposalIDs(ctx)
		if got != nil || !errors.Is(err, boom) {
			t.Errorf("filedProposalIDs = %v, %v; want a nil map and %v", got, err, boom)
		}
	})

	t.Run("a failed create returns its error, and fileProposal returns an empty id", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("bd failed")
		if id, err := (beadsProposalFiler{client: failingClient{err: boom}}).fileProposal(ctx, "proposal: Alpha", "text"); id != "" || !errors.Is(err, boom) {
			t.Errorf("fileProposal = %q, %v; want \"\" and %v", id, err, boom)
		}
	})

	t.Run("newBeadsProposalFiler returns a filer whose client is set", func(t *testing.T) {
		t.Parallel()
		f := newBeadsProposalFiler(t.TempDir(), "bd")
		if f == nil || f.client == nil {
			t.Errorf("newBeadsProposalFiler = %+v; want a filer with its client set", f)
		}
	})

	t.Run("unsettled reports the open, closed and approved proposal beads and leaves out the settled and the unmarked ones", func(t *testing.T) {
		t.Parallel()
		f := beadsfake.New()
		create := func(desc string, labels ...string) string {
			t.Helper()
			is, err := f.Create(beads.CreateOptions{Title: "proposal: Alpha", Description: desc, Labels: labels})
			if err != nil {
				t.Fatal(err)
			}
			return is.ID
		}
		open := create("Proposal: p-open\n\nAsk.", proposalLabel, proposalNeedsLabel)
		closed := create("Proposal: p-closed\n\nAsk.", proposalLabel)
		if err := f.Close(closed); err != nil {
			t.Fatal(err)
		}
		// A bead still carrying the retired approve label is unsettled like any other.
		const retiredApproveLabel = "operator-approved"
		approved := create("Proposal: p-approved\n\nAsk.", proposalLabel, retiredApproveLabel)
		create("Proposal: p-settled\n\nAsk.", proposalLabel, proposalSettledLabel)
		create("Notes first.\nProposal: p-late\n\nAsk.", proposalLabel)

		got, err := beadsProposalFiler{client: f}.unsettled(ctx)
		if err != nil {
			t.Fatalf("unsettled error = %v; want nil", err)
		}
		want := map[string]proposalBead{
			"p-open":     {ID: open, ProposalID: "p-open"},
			"p-closed":   {ID: closed, ProposalID: "p-closed"},
			"p-approved": {ID: approved, ProposalID: "p-approved"},
		}
		byProposal := map[string]proposalBead{}
		for _, p := range got {
			byProposal[p.ProposalID] = p
		}
		if len(got) != len(want) || !reflect.DeepEqual(byProposal, want) {
			t.Errorf("unsettled = %+v; want %+v (the settled bead and the one with no Proposal: first line left out)", got, want)
		}
	})

	t.Run("a Proposal: line with no id returns an error and a nil list", func(t *testing.T) {
		t.Parallel()
		f := beadsfake.New()
		if _, err := f.Create(beads.CreateOptions{Title: "proposal: Alpha", Description: "Proposal:   \n\nAsk.", Labels: []string{proposalLabel}}); err != nil {
			t.Fatal(err)
		}
		got, err := beadsProposalFiler{client: f}.unsettled(ctx)
		if err == nil || got != nil {
			t.Errorf("unsettled = %+v, %v; want a nil list and an error naming the bead", got, err)
		}
	})

	t.Run("a failed list returns its error and a nil list", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("bd failed")
		got, err := beadsProposalFiler{client: failingClient{err: boom}}.unsettled(ctx)
		if got != nil || !errors.Is(err, boom) {
			t.Errorf("unsettled = %+v, %v; want a nil list and %v", got, err, boom)
		}
	})
}
