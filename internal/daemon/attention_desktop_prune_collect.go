package daemon

import (
	"context"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/hostprobe"
)

const hostProbeDesktopPrune = "Docker Desktop cleanup"

// desktopPruneProbe is the host read for the cleanup duty; both production hosts implement it (gt-twu13x) and only a test fake lacks it (gt-m662a3).
type desktopPruneProbe interface {
	DesktopPrune() (*hostprobe.Field[hostprobe.DesktopPrune], error)
}

// collectHostDesktopPrune raises the cleanup duty's item from the published
// reading; a refused file or the sentinel keeps the earlier item (gt-m662a3).
func (s *attentionSources) collectHostDesktopPrune(context.Context) ([]attention.Item, error) {
	probe, ok := s.host.(desktopPruneProbe)
	if !ok {
		return nil, nil
	}
	field, err := probe.DesktopPrune()
	if err != nil {
		return s.hostProbeFailed(hostProbeDesktopPrune, err, attention.KindHostDesktopPrune), nil
	}
	if field == nil {
		return nil, nil
	}
	return attention.DesktopPruneItems(field.Err, field.Value.LastGood, s.now), nil
}
