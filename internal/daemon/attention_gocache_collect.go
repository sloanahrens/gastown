package daemon

import (
	"context"
	"errors"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/hostprobe"
)

const hostProbeGoCache = "go cache trim"

// errGoCacheTrimNotPublished says the Go cache trim state exists only in the
// probe file, which the daemon reads in container mode. Outside container mode
// the read fails with this, so the trim duty raises its probe item rather than
// raising nothing (gt-8qdmcl).
var errGoCacheTrimNotPublished = errors.New("the Go cache trim state is published only in the probe file, which the daemon reads in container mode")

// goCacheTrimProbe is the optional host read for the Go cache duty. Only the
// Mac's probe file carries it, so the read stays off hostProbes and its fakes (gt-vlzm42).
type goCacheTrimProbe interface {
	// GoCacheTrim is the published reading, nil for a file without the field.
	GoCacheTrim() (*hostprobe.Field[hostprobe.GoCacheTrim], error)
}

// GoCacheTrim is the probe file's field; a refused file is an error, never a
// nil field that would read as no trim (gt-vlzm42).
func (p fileHostProbes) GoCacheTrim() (*hostprobe.Field[hostprobe.GoCacheTrim], error) {
	pr, err := p.probes()
	if err != nil {
		return nil, err
	}
	return pr.GoCacheTrim, nil
}

// GoCacheTrim reports the trim duty as unreadable here: the machine the daemon
// runs on has no published trim state, so a silent nil would raise nothing
// (gt-8qdmcl).
func (systemHostProbes) GoCacheTrim() (*hostprobe.Field[hostprobe.GoCacheTrim], error) {
	return nil, errGoCacheTrimNotPublished
}

// collectHostGoCacheTrim raises the Go cache duty's item from the published
// reading; a refused file, or a host that cannot read it, keeps the item an
// earlier tick raised and raises the probe item (gt-vlzm42, gt-8qdmcl).
func (s *attentionSources) collectHostGoCacheTrim(context.Context) ([]attention.Item, error) {
	// Only a test fake lacks the method: every production host is a
	// fileHostProbes or a systemHostProbes, and both implement it (gt-8qdmcl).
	probe, ok := s.host.(goCacheTrimProbe)
	if !ok {
		return nil, nil
	}
	field, err := probe.GoCacheTrim()
	if err != nil {
		return s.hostProbeFailed(hostProbeGoCache, err, attention.KindHostGoCacheTrim), nil
	}
	if field == nil {
		return nil, nil
	}
	return attention.GoCacheTrimItems(field.Err, field.Value.LastGood, s.now), nil
}
