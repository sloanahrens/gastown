package daemon

import (
	"context"
	"errors"
	"io"
	"log"
	"slices"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
)

type cancelingListBeads struct {
	cancel context.CancelFunc
	calls  []string
}

func (b *cancelingListBeads) open([]string, time.Duration) workBeadReader { return b }

func (b *cancelingListBeads) List(opts beads.ListOptions) ([]*beads.Issue, error) {
	b.calls = append(b.calls, opts.Label)
	if b.cancel != nil {
		b.cancel()
		b.cancel = nil
	}
	return nil, nil
}

func (b *cancelingListBeads) Show(id string) (*beads.Issue, error) {
	b.calls = append(b.calls, "show "+id)
	return &beads.Issue{ID: id}, nil
}

func cancelReadSources(t *testing.T, b *cancelingListBeads) *attentionSources {
	t.Helper()
	d := &Daemon{
		config:         &Config{TownRoot: t.TempDir()},
		logger:         log.New(io.Discard, "", 0),
		openWorkBeads:  b.open,
		forgejoBaseURL: noForgejo,
		patrolConfig:   &DaemonPatrolConfig{Patrols: &PatrolsConfig{LandingWorker: &LandingWorkerConfig{Enabled: true}}},
	}
	d.knownRigsCache, d.knownRigsCacheValid = []string{"alpha"}, true
	return d.attentionSources(time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC))
}

func TestAttentionReadCancel_RejectedTwiceStopsAfterCanceledFirstList(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	bd := &cancelingListBeads{cancel: cancel}
	_, err := cancelReadSources(t, bd).collectRejectedTwice(ctx)
	if !errors.Is(err, context.Canceled) || len(bd.calls) != 1 {
		t.Fatalf("collectRejectedTwice = %v after %d calls; want context.Canceled after 1", err, len(bd.calls))
	}
}

func TestAttentionReadCancel_HoldStaleStopsAfterCanceledFirstList(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	bd := &cancelingListBeads{cancel: cancel}
	_, err := cancelReadSources(t, bd).collectHoldStale(ctx)
	if !errors.Is(err, context.Canceled) || len(bd.calls) != 1 {
		t.Fatalf("collectHoldStale = %v after %d calls; want context.Canceled after 1", err, len(bd.calls))
	}
}

func TestAttentionReadCancel_ReworkNoteRefusesCanceledContext(t *testing.T) {
	t.Parallel()
	bd := &cancelingListBeads{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := cancelReadSources(t, bd).reworkNote(ctx, "alpha", "gt-abc")
	if !errors.Is(err, context.Canceled) || len(bd.calls) != 0 {
		t.Fatalf("reworkNote = %v after %d calls; want context.Canceled and no bead read", err, len(bd.calls))
	}
}

func TestAttentionReadCancel_ReworkListsAllFourLabelsWhenLive(t *testing.T) {
	t.Parallel()
	bd := &cancelingListBeads{}
	_, err := cancelReadSources(t, bd).rework(context.Background(), "alpha")
	want := []string{land.LabelRework, land.LabelNeedsHuman, land.LabelNeedsOverseer, land.LabelNeedsOperator}
	if err != nil || !slices.Equal(bd.calls, want) {
		t.Fatalf("rework = %v listing %v; want %v", err, bd.calls, want)
	}
}
