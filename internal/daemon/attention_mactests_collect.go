package daemon

import (
	"context"
	"errors"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/hostprobe"
)

const hostProbeMacTests = "Mac tests"

// errMacTestsNotPublished says the Mac test state exists only in the probe
// file; outside container mode the read fails with this so the duty raises its
// probe item rather than silence.
var errMacTestsNotPublished = errors.New("the Mac test state is published only in the probe file, which the daemon reads in container mode")

// MacTests is the probe file's field; a refused file is an error, never a nil
// field that would read as no Mac test result.
func (p fileHostProbes) MacTests() (*hostprobe.Field[hostprobe.MacTests], error) {
	pr, err := p.probes()
	if err != nil {
		return nil, err
	}
	return pr.MacTests, nil
}

func (systemHostProbes) MacTests() (*hostprobe.Field[hostprobe.MacTests], error) {
	return nil, errMacTestsNotPublished
}

// collectHostMacTests raises the Mac test duty's item from the published
// reading; a refused file keeps the item an earlier tick raised and raises the
// probe item.
func (s *attentionSources) collectHostMacTests(context.Context) ([]attention.Item, error) {
	field, err := s.host.MacTests()
	if err != nil {
		return s.hostProbeFailed(hostProbeMacTests, err, attention.KindHostMacTests), nil
	}
	if field == nil {
		return nil, nil
	}
	var own string
	if s.ownCommit != nil {
		own = s.ownCommit()
	}
	return attention.MacTestsItems(field.Err, field.Value, own, s.daemonStart(), s.now), nil
}
