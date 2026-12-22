package daemon

import (
	"context"
	"errors"
	"reflect"
	"testing"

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
}
