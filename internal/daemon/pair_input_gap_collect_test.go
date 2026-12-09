package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/forgejo"
)

// TestPairInputGapIsCollected: a pass over a rig whose newest images build's log holds the note collects the item through the attention source.
func TestPairInputGapIsCollected(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	fx.api.runs = []forgejo.ActionRun{{ID: 1, Status: deployRunSucceeded, CommitSHA: strings.Repeat("e", 40), WorkflowID: pairReadyImagesWorkflow}}
	fx.api.jobs = map[int64][]forgejo.ActionRunJob{1: {{ID: 10}}}
	fx.api.logs = map[int64]string{10: inputGapNoteLog}
	fx.run(pairT0)
	got, err := (&attentionSources{pairReady: fx.check.observed}).collectPairInputListGap(context.Background())
	if err != nil || len(got) != 1 || got[0].Key != "deploy-pair-input-list-gap:gastown" || got[0].Kind != attention.KindDeployPairInputListGap {
		t.Fatalf("collectPairInputListGap = %+v, %v; want the one input-gap item", got, err)
	}
}

// TestPairInputGapCollectorIsRegistered: the attention sources list the kind, so the item the check holds reaches the queue.
func TestPairInputGapCollectorIsRegistered(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC))
	for _, c := range f.src.collectors() {
		if c.kind == attention.KindDeployPairInputListGap {
			return
		}
	}
	t.Fatalf("no collector is registered for %s", attention.KindDeployPairInputListGap)
}

// TestPairInputGapSurvivesAnUnreadRig: a rig whose read fails keeps the gap item it held and adds the check's unreadable item.
func TestPairInputGapSurvivesAnUnreadRig(t *testing.T) {
	t.Parallel()
	it := attention.Item{Key: "deploy-pair-input-list-gap:gastown", Kind: attention.KindDeployPairInputListGap, Rig: "gastown"}
	unreadable := pairReadyUnreadableItem("gastown", errors.New("boom"))
	got := pairReadyKept([]attention.Item{it}, 1, unreadable, pairReadyRefusal{}, "")
	var keys []string
	for _, kept := range got {
		keys = append(keys, kept.Key)
	}
	if want := []string{it.Key, unreadable.Key}; !slices.Equal(keys, want) {
		t.Fatalf("pairReadyKept = %v, want %v (held item kept, unreadable item added)", keys, want)
	}
}
