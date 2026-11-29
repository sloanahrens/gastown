package daemon

import (
	"errors"
	"fmt"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
)

// releaseAckedDuties releases each parked duty whose duty-failed item was
// acknowledged after the park, so the duty runs again. Nothing releases a duty
// by elapsed time. An unreadable record or acks file releases nothing and is
// returned; a failed release is joined into the result and the remaining duties
// are still tried (gt-9audil).
func (d *Daemon) releaseAckedDuties() error {
	// An empty root would read a path no writer uses, so an acked park would
	// never release.
	if d.config == nil || d.config.TownRoot == "" {
		return errors.New("release acked duties: no town root")
	}
	townRoot := d.config.TownRoot
	state, err := ReadDutyState(townRoot)
	if err != nil {
		return fmt.Errorf("release acked duties: %w", err)
	}
	acks, err := attention.ReadAcks(townRoot)
	if err != nil {
		return fmt.Errorf("release acked duties: read acknowledgements: %w", err)
	}
	ackedAt := make(map[string]time.Time, len(acks.Acks))
	for _, ack := range acks.Acks {
		ackedAt[ack.Key] = ack.At
	}
	var errs []error
	for _, rec := range state.Duties {
		park := rec.Parked
		if park == nil {
			continue
		}
		at, ok := ackedAt[dutyFailedKey(rec.Name)]
		if !ok || !at.After(park.Since) {
			continue
		}
		if err := releaseDutyParkedAt(townRoot, rec.Name, park.Since); err != nil {
			errs = append(errs, fmt.Errorf("release duty %s: %w", rec.Name, err))
		}
	}
	return errors.Join(errs...)
}

// releaseDutyParkedAt clears duty's park only while it is still the park whose
// Since is since, so a release decided from an older read cannot clear a newer
// park (gt-9audil).
func releaseDutyParkedAt(townRoot, duty string, since time.Time) error {
	return updateDuty(townRoot, duty, "release", func(r *DutyRecord) {
		if r.Parked != nil && r.Parked.Since.Equal(since) {
			r.Parked = nil
		}
	})
}

// dutyFailedKey is the attention key one parked duty's item carries, which the
// operator acks to release it.
func dutyFailedKey(duty string) string {
	return dutyFailedKeyPrefix + duty
}
