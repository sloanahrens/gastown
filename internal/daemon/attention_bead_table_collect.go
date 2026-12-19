package daemon

import (
	"context"

	"github.com/steveyegge/gastown/internal/attention"
)

const hostProbeBeadTablePublish = "bead table publisher"

// collectHostBeadTablePublish raises the publisher duty's item from the
// published reading; a nil field raises none on purpose, since a Mac watch
// that does not publish it yet is not a failure (gt-c1bq96).
func (s *attentionSources) collectHostBeadTablePublish(context.Context) ([]attention.Item, error) {
	field, err := s.host.BeadTablePublish()
	if err != nil {
		return s.hostProbeFailed(hostProbeBeadTablePublish, err, attention.KindHostBeadTablePublish), nil
	}
	if field == nil {
		return nil, nil
	}
	return attention.BeadTablePublishItems(field.Err, field.Value.LastGood, s.now), nil
}
