package daemon

import (
	"context"
	"errors"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/hostprobe"
)

const hostProbeDeployerCerts = "deployer certificates"

// deployerCertsAbsent is the failure a probe file without the field judges: a
// nil field is not healthy here, unlike the backup duty, because gt-mac-watch
// is what publishes the expiry dates (gt-gmplde).
const deployerCertsAbsent = "the probe file carries no certificate expiry; gt-mac-watch does not report it"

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

// collectHostDeployerCerts raises the deployer certificate items from the
// published readings; a refused file, or a host that cannot read it, keeps the
// item an earlier tick raised and raises the probe item (gt-gmplde).
func (s *attentionSources) collectHostDeployerCerts(context.Context) ([]attention.Item, error) {
	field, err := s.host.DeployerCerts()
	if err != nil {
		return s.hostProbeFailed(hostProbeDeployerCerts, err, attention.KindHostDeployerCert), nil
	}
	if field == nil {
		return attention.DeployerCertItems(deployerCertsAbsent, nil, s.now), nil
	}
	return attention.DeployerCertItems(field.Err, deployerCertReadings(field.Value), s.now), nil
}

// deployerCertReadings maps the probe file's entries to the judge's readings.
func deployerCertReadings(certs []hostprobe.DeployerCert) []attention.DeployerCertReading {
	readings := make([]attention.DeployerCertReading, 0, len(certs))
	for _, c := range certs {
		readings = append(readings, attention.DeployerCertReading{Name: c.Name, NotAfter: c.NotAfter, Err: c.Err})
	}
	return readings
}
