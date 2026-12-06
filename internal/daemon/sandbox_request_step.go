package daemon

// The heartbeat's sandbox CPU request step runs the request pass
// (sandbox_request_pass.go) over the town's sandbox records. Its probes are the
// ones the patrol's record pass uses, and its lower call goes through the
// kubeconfig the disk maintenance reads the sandbox cluster with (gt-y3lxve).

import (
	"context"
	"fmt"
	"time"

	"github.com/steveyegge/gastown/internal/session"
)

// sandboxRequestStepTimeout bounds one pod's lowering: a kubectl call through
// the daemon's runner.
const sandboxRequestStepTimeout = 30 * time.Second

// sandboxRequestStep runs the request pass once for this heartbeat. The pass is
// built fresh each time, so its seams are read when it runs; only the seats it
// has lowered or refused are kept on the daemon, so each is acted on once.
func (d *Daemon) sandboxRequestStep() {
	host := &patrolScanHost{d: d, sandboxEndedMarker: d.sandboxRequestEndedMarker}
	kubeconfig := diskMaintKubeconfig(d.config.TownRoot, d.diskMaintenanceSeams().getenv)
	pass := &sandboxRequestPass{
		records: func() ([]session.SandboxRecord, error) { return d.sandboxRequestRecords(host) },
		live:    host.sandboxSeatSessionLive,
		marker:  host.sandboxEndedMarkerSet,
		lower: func(rec session.SandboxRecord) error {
			if !d.sandboxRequestSeatSession(rec) {
				return fmt.Errorf("%w: sandbox record names session %q, which is not a seat session of rig %q", errSandboxRequestRefused, rec.Session, rec.Rig)
			}
			ctx, cancel := context.WithTimeout(context.Background(), sandboxRequestStepTimeout)
			defer cancel()
			return d.lowerSandboxCPURequest(ctx, kubeconfig, sandboxRequestLowerPodPrefix+rec.Session)
		},
		logf:    d.sandboxRequestLogf,
		lowered: d.sandboxRequestLowered,
		refused: d.sandboxRequestRefused,
	}
	pass.run()
	d.sandboxRequestLowered = pass.lowered
	d.sandboxRequestRefused = pass.refused
}

// sandboxRequestRecords lists the town's sandbox records. A record that cannot
// be read is left out, so its request stays as it is. A listing that fails
// returns the error, and the pass lowers nothing.
func (d *Daemon) sandboxRequestRecords(host *patrolScanHost) ([]session.SandboxRecord, error) {
	names, err := session.SandboxSessions(host.town())
	if err != nil {
		return nil, err
	}
	var recs []session.SandboxRecord
	for _, name := range names {
		rec, ok, err := host.readSandboxRecord(name)
		if err != nil {
			d.sandboxRequestLogf("sandbox request pass: seat %s: cannot read its record, so its request is not lowered: %v", name, err)
			continue
		}
		if ok {
			recs = append(recs, rec)
		}
	}
	return recs, nil
}

// sandboxRequestSeatSession reports whether rec names a seat's session: the
// registry lists rec.Rig and rec.Session is its polecat's name for rec.Polecat.
// Only such a name reaches the pod name.
func (d *Daemon) sandboxRequestSeatSession(rec session.SandboxRecord) bool {
	prefix, ok := d.prefixRegistry().AllRigs()[rec.Rig]
	if rec.Polecat == "" || !ok {
		return false
	}
	return rec.Session == session.PolecatSessionName(prefix, rec.Polecat) &&
		session.ValidSandboxSessionName(rec.Session)
}

// sandboxRequestLogf writes one line to the daemon log when there is a logger.
func (d *Daemon) sandboxRequestLogf(format string, args ...any) {
	if d.logger != nil {
		d.logger.Printf(format, args...)
	}
}
