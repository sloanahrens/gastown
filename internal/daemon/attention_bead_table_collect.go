package daemon

import (
	"context"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/hostprobe"
)

const hostProbeBeadTablePublish = "bead table publisher"

// beadTablePublishProbe is the optional host read both production hosts
// implement; only a test fake can lack it.
type beadTablePublishProbe interface {
	BeadTablePublish() (*hostprobe.Field[hostprobe.BeadTablePublish], error)
}

// collectHostBeadTablePublish raises the publisher duty's item from the
// published reading; a nil field raises none on purpose, since a Mac watch
// that does not publish it yet is not a failure (gt-c1bq96).
func (s *attentionSources) collectHostBeadTablePublish(context.Context) ([]attention.Item, error) {
	host, ok := s.host.(beadTablePublishProbe)
	if !ok {
		// Only a test fake can lack the read; the branch keeps existing fakes
		// unchanged.
		return nil, nil
	}
	field, err := host.BeadTablePublish()
	if err != nil {
		return s.hostProbeFailed(hostProbeBeadTablePublish, err, attention.KindHostBeadTablePublish), nil
	}
	if field == nil {
		return nil, nil
	}
	return attention.BeadTablePublishItems(field.Err, field.Value.LastGood, s.now), nil
}
