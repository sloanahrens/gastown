package daemon

import (
	"context"

	"github.com/steveyegge/gastown/internal/attention"
)

// collectBirdRejections raises one low item per crew bird over the om rejection
// line (gt-h7lnu0); a failed read keeps the previous bird items beside the check.
func (s *attentionSources) collectBirdRejections(context.Context) ([]attention.Item, error) {
	if s.d == nil {
		return nil, nil
	}
	reviews, err := recentBirdReviews(s.d.config.TownRoot, s.now)
	if err != nil {
		return birdRejectionsUnrunnable(s.prev, err), nil
	}
	var items []attention.Item
	for _, r := range reviews {
		if it, ok := attention.BirdRejectionItem(r.Name, r.Approvals, r.Rejected); ok {
			items = append(items, it)
		}
	}
	return items, nil
}
