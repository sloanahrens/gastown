package daemon

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/session"
)

// outboxPollBead answers the bead a running seat's outbox request is filed
// under: the bead its sandbox record names, else the bead its intent record
// says it was slung on. A record names one only for a seat spawned with the
// field, so an older record falls through to the sling. A failed record read
// and a seat that both records leave unnamed are errors naming the seat, never
// a request filed under no bead.
func outboxPollBead(rec session.SandboxRecord, read func(rig, polecat string) (intent.Record, error)) (string, error) {
	if rec.WorkBead != "" {
		return rec.WorkBead, nil
	}
	slung, err := read(rec.Rig, rec.Polecat)
	if err != nil {
		return "", fmt.Errorf("read the intent record of seat %s (%s/%s): %w", rec.Session, rec.Rig, rec.Polecat, err)
	}
	if slung.SlungBead == "" {
		return "", fmt.Errorf("seat %s (%s/%s) names no bead: neither its sandbox record nor its intent record does", rec.Session, rec.Rig, rec.Polecat)
	}
	return slung.SlungBead, nil
}
