package daemon

import (
	"context"

	"github.com/steveyegge/gastown/internal/attention"
)

// collectBirdDirectives names the in-progress birds whose latest directive
// proof line is not a live polecat directive. A failed list or hash read gives
// one item naming the error; an empty list reads no hashes.
func (s *attentionSources) collectBirdDirectives(ctx context.Context) ([]attention.Item, error) {
	if s.d == nil || s.holdBeads == nil {
		return nil, nil
	}
	list, err := s.holdBeads(ctx, "gastown", "handoff")
	if err != nil {
		return []attention.Item{birdDirectivesUnrunnable(err)}, nil
	}
	if len(list) == 0 {
		return nil, nil
	}
	current, err := currentDirectiveHashes(s.d.config.TownRoot)
	if err != nil {
		return []attention.Item{birdDirectivesUnrunnable(err)}, nil
	}
	if item, ok := attention.BirdDirectiveItem(staleBirdProofs(list, current, s.now)); ok {
		return []attention.Item{item}, nil
	}
	return nil, nil
}

// birdDirectivesUnrunnable is the item a check that cannot run raises.
func birdDirectivesUnrunnable(err error) attention.Item {
	return attention.Item{
		Key: "bird-directives", Kind: attention.KindBirdDirectives,
		Severity: attention.SeverityLow, Summary: "the directive proof check cannot run: " + err.Error(),
	}
}
