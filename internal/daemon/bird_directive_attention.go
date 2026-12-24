package daemon

import (
	"context"
	"strings"

	"github.com/steveyegge/gastown/internal/attention"
)

// collectBirdDirectives raises one item per in-progress bird whose latest proof
// line is not a live polecat directive. A failed read keeps the previous bird
// items; an empty list reads no hashes.
func (s *attentionSources) collectBirdDirectives(ctx context.Context) ([]attention.Item, error) {
	if s.d == nil || s.holdBeads == nil {
		return nil, nil
	}
	list, err := s.holdBeads(ctx, "gastown", "handoff")
	if err != nil {
		return s.birdDirectivesUnrunnable(err), nil
	}
	if len(list) == 0 {
		return nil, nil
	}
	current, err := currentDirectiveHashes(s.d.config.TownRoot)
	if err != nil {
		return s.birdDirectivesUnrunnable(err), nil
	}
	var items []attention.Item
	for _, bird := range staleBirdProofs(list, current, s.now) {
		items = append(items, attention.BirdDirectiveItem(bird))
	}
	return items, nil
}

// birdDirectivesUnrunnable is the check item, plus the per-bird items the last
// tick raised: without them one failed read drops every bird's item and its ack.
func (s *attentionSources) birdDirectivesUnrunnable(err error) []attention.Item {
	items := []attention.Item{{
		Key: "bird-directives-check", Kind: attention.KindBirdDirectives,
		Severity: attention.SeverityLow, Summary: "the directive proof check cannot run: " + err.Error(),
	}}
	for _, it := range s.prev.Items {
		if it.Kind == attention.KindBirdDirectives && strings.HasPrefix(it.Key, "bird-directives:") {
			items = append(items, it)
		}
	}
	return items
}
