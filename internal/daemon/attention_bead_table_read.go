package daemon

import (
	"errors"

	"github.com/steveyegge/gastown/internal/hostprobe"
)

// errBeadTablePublishNotPublished says the bead table publisher's state exists
// only in the probe file the daemon reads in container mode; on the machine
// itself a nil field would read as a host that never published, so the read
// fails with this.
var errBeadTablePublishNotPublished = errors.New("the bead table publisher's state is published only in the probe file, which the daemon reads in container mode")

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

// BeadTablePublish reports the publisher's state as unreadable on the machine itself.
func (systemHostProbes) BeadTablePublish() (*hostprobe.Field[hostprobe.BeadTablePublish], error) {
	return nil, errBeadTablePublishNotPublished
}
