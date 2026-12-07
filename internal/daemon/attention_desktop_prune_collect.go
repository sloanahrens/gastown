package daemon

import (
	"context"

	"github.com/steveyegge/gastown/internal/attention"
)

const hostProbeDesktopPrune = "Docker Desktop cleanup"

// collectHostDesktopPrune raises the cleanup duty's item from the published
// reading; a refused file or the sentinel keeps the earlier item (gt-m662a3).
func (s *attentionSources) collectHostDesktopPrune(context.Context) ([]attention.Item, error) {
	field, err := s.host.DesktopPrune()
	if err != nil {
		return s.hostProbeFailed(hostProbeDesktopPrune, err, attention.KindHostDesktopPrune), nil
	}
	if field == nil {
		return nil, nil
	}
	return attention.DesktopPruneItems(field.Err, field.Value.LastGood, s.now), nil
}
