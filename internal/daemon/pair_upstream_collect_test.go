package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/forgejo"
)

// newestBuildFailsAPI fails the newest-build listing the gap and upstream reads make.
type newestBuildFailsAPI struct{ *fakePairAPI }

func (f newestBuildFailsAPI) ListRuns(ctx context.Context, owner, repo string, filter forgejo.RunFilter) (*forgejo.RunList, error) {
	if filter.Limit == 1 {
		return nil, errors.New("forgejo answered 500 on the newest build")
	}
	return f.fakePairAPI.ListRuns(ctx, owner, repo, filter)
}

// TestPairUpstreamWarnCollectorIsRegistered: the kind's collector returns the held item.
func TestPairUpstreamWarnCollectorIsRegistered(t *testing.T) {
	t.Parallel()
	it := attention.Item{Key: "deploy-pair-upstream-warn:gastown", Kind: attention.KindDeployPairUpstreamWarn, Rig: "gastown"}
	s := &attentionSources{pairReady: func() []attention.Item { return []attention.Item{it} }}
	for _, c := range s.collectors() {
		if c.kind == attention.KindDeployPairUpstreamWarn {
			if got, err := c.collect(context.Background()); err != nil || len(got) != 1 || got[0].Key != it.Key {
				t.Fatalf("collector for %s = %+v, %v; want the one upstream-warn item", c.kind, got, err)
			}
			return
		}
	}
	t.Fatalf("no collector is registered for %s", attention.KindDeployPairUpstreamWarn)
}

// TestPairUpstreamWarnListingFailureRaisesOneUnreadable: a failed listing raises one unreadable item, and keeps the held warning.
func TestPairUpstreamWarnListingFailureRaisesOneUnreadable(t *testing.T) {
	t.Parallel()
	held := attention.Item{Key: "deploy-pair-upstream-warn:gastown", Kind: attention.KindDeployPairUpstreamWarn, Rig: "gastown"}
	fx := newPairFixture(t)
	fx.apiOverride = newestBuildFailsAPI{fx.api}
	fx.check.held = map[string][]attention.Item{"gastown": {held}}
	fx.run(pairT0)
	got := fx.check.observed()
	unreadable := 0
	for _, it := range got {
		if it.Kind == attention.KindDeployPairUnreadable {
			unreadable++
		}
	}
	if unreadable != 1 || !slices.ContainsFunc(got, func(it attention.Item) bool { return it.Key == held.Key }) {
		t.Fatalf("observed = %+v, want one unreadable item and the held upstream warning", got)
	}
}

// TestPairUpstreamWarnSurvivesAnUnreadRig: an unread rig keeps the warning it held.
func TestPairUpstreamWarnSurvivesAnUnreadRig(t *testing.T) {
	t.Parallel()
	held := attention.Item{Key: "deploy-pair-upstream-warn:gastown", Kind: attention.KindDeployPairUpstreamWarn, Rig: "gastown"}
	fx := newPairFixture(t)
	fx.rigErr = errors.New("boom")
	fx.check.held = map[string][]attention.Item{"gastown": {held}}
	fx.run(pairT0)
	got := fx.check.observed()
	if len(got) != 2 || !slices.ContainsFunc(got, func(it attention.Item) bool { return it.Key == held.Key }) {
		t.Fatalf("observed = %+v, want the held upstream warning and gastown's unreadable item", got)
	}
}
