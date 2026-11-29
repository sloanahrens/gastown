package daemon

import (
	"errors"
	"fmt"
	"time"
)

// parkDuties parks each of duties in the duty record under the town root at at
// for reason, through ParkDuty. A failed park does not stop the others: the
// errors come back joined, each naming its duty (gt-u3esmo).
func (d *Daemon) parkDuties(duties []string, at time.Time, reason string) error {
	var townRoot string
	if d.config != nil {
		townRoot = d.config.TownRoot
	}
	var errs []error
	for _, duty := range duties {
		if err := ParkDuty(townRoot, duty, at, reason); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// parkOrRemember parks duties and, when the park cannot be written, remembers
// them, logs the failure and escalates once under duty-failed:unrecorded (gt-pqzv4x).
func (d *Daemon) parkOrRemember(duties []string, at time.Time, reason string) {
	if err := d.parkDuties(duties, at, reason); err != nil {
		d.rememberUnrecorded(duties)
		if d.logger != nil {
			d.logger.Printf("reconciler: cannot park duties: %v", err)
		}
		d.escalateAlert(dutyFailedKeyPrefix+"unrecorded", "reconciler", fmt.Sprintf("cannot park duties %v: %v", duties, err))
	}
}
