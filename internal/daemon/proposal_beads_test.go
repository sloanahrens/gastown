package daemon

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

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
		approved := create("Proposal: p-approved\n\nAsk.", proposalLabel, proposalApprovedLabel)
		create("Proposal: p-settled\n\nAsk.", proposalLabel, proposalSettledLabel)
		create("Notes first.\nProposal: p-late\n\nAsk.", proposalLabel)

		got, err := beadsProposalFiler{client: f}.unsettled(ctx)
		if err != nil {
			t.Fatalf("unsettled error = %v; want nil", err)
		}
		want := map[string]proposalBead{
			"p-open":     {ID: open, ProposalID: "p-open"},
			"p-closed":   {ID: closed, ProposalID: "p-closed", Closed: true},
			"p-approved": {ID: approved, ProposalID: "p-approved", Approved: true},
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
