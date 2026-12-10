package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/forgejo"
)

// TestPairInputGapIsCollected: the pass raises the input-gap item, and its collector returns it.
func TestPairInputGapIsCollected(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	fx.api.gapClean = false
	fx.api.runs = []forgejo.ActionRun{{ID: 1, Status: deployRunSucceeded, CommitSHA: strings.Repeat("e", 40), WorkflowID: pairReadyImagesWorkflow}}
	fx.api.jobs = map[int64][]forgejo.ActionRunJob{1: {{ID: 10}}}
	fx.api.logs = map[int64]string{10: inputGapNoteLog}
	fx.run(pairT0)
	got, err := (&attentionSources{pairReady: fx.check.observed}).collectPairInputListGap(context.Background())
	if err != nil || len(got) != 1 || got[0].Key != "deploy-pair-input-list-gap:gastown" {
		t.Fatalf("collectPairInputListGap = %+v, %v; want the one input-gap item", got, err)
	}
}

// TestPairInputGapCollectorIsRegistered: the kind is registered and its collector returns the held item.
func TestPairInputGapCollectorIsRegistered(t *testing.T) {
	t.Parallel()
	it := attention.Item{Key: "deploy-pair-input-list-gap:gastown", Kind: attention.KindDeployPairInputListGap, Rig: "gastown"}
	s := &attentionSources{pairReady: func() []attention.Item {
		return []attention.Item{it, {Key: "deploy-pair-ready:gastown", Kind: attention.KindDeployPairReady}}
	}}
	for _, c := range s.collectors() {
		if c.kind == attention.KindDeployPairInputListGap {
			got, err := c.collect(context.Background())
			if err != nil || len(got) != 1 || got[0].Key != it.Key {
				t.Fatalf("collector for %s = %+v, %v; want the one input-gap item", c.kind, got, err)
			}
			return
		}
	}
	t.Fatalf("no collector is registered for %s", attention.KindDeployPairInputListGap)
}

// TestPairInputGapSurvivesAnUnreadRig: an unread rig keeps the gap item it held
// and adds the check's unreadable item for it.
func TestPairInputGapSurvivesAnUnreadRig(t *testing.T) {
	t.Parallel()
	it := attention.Item{Key: "deploy-pair-input-list-gap:gastown", Kind: attention.KindDeployPairInputListGap, Rig: "gastown"}
	fx := newPairFixture(t)
	fx.rigErr = errors.New("boom")
	fx.check.held = map[string][]attention.Item{"gastown": {it}}
	fx.run(pairT0)
	got := fx.check.observed()
	if len(got) != 2 || got[0].Key != it.Key || got[1].Kind != attention.KindDeployPairUnreadable || got[1].Rig != "gastown" {
		t.Fatalf("observed = %+v, want the held item and gastown's unreadable item", got)
	}
}
