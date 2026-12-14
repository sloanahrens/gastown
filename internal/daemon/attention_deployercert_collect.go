package daemon

import (
	"errors"

	"github.com/steveyegge/gastown/internal/hostprobe"
)

// errDeployerCertsNotPublished says the deployer certificate expiry exists only
// in the probe file the daemon reads in container mode; outside it the read
// fails rather than reading as no certificates to check.
var errDeployerCertsNotPublished = errors.New("the deployer certificate expiry is published only in the probe file, which the daemon reads in container mode")

// DeployerCerts is the probe file's field; a refused file is an error, never a
// nil field that would read as no certificates to check.
func (p fileHostProbes) DeployerCerts() (*hostprobe.Field[[]hostprobe.DeployerCert], error) {
	pr, err := p.probes()
	if err != nil {
		return nil, err
	}
	return pr.DeployerCerts, nil
}

// DeployerCerts reports the expiry as unreadable on the machine itself: the
// reading is published only in the probe file.
func (systemHostProbes) DeployerCerts() (*hostprobe.Field[[]hostprobe.DeployerCert], error) {
	return nil, errDeployerCertsNotPublished
}
