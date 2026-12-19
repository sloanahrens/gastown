package daemon

import (
	"github.com/steveyegge/gastown/internal/hostprobe"
)

// BeadTablePublish is the probe file's field: when this host last published the
// daily bead-table.csv. A refused file is an error, never a nil field that would
// read as a publish that never happened.
func (p fileHostProbes) BeadTablePublish() (*hostprobe.Field[hostprobe.BeadTablePublish], error) {
	pr, err := p.probes()
	if err != nil {
		return nil, err
	}
	return pr.BeadTablePublish, nil
}
