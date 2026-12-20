package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/steveyegge/gastown/internal/peopleeater"
)

// The people_eater patrol (gt-cm5igf): its stable alert keys and Evaluate line mapping.

// peopleEaterPatrol is the patrol's name in daemon.patrols and in
// daemon.container_off.
const peopleEaterPatrol = "people_eater"

// Alert keys for the patrol's two conditions, so a repeat records on the open escalation.
const (
	alertKeyPeopleEaterSoft        = "people_eater:soft"
	alertKeyPeopleEaterUnreachable = "people_eater:unreachable"
)

// peopleEaterAlertKeys is every key the patrol files a condition under, so a
// clear pass can close the ones a reading did not raise.
var peopleEaterAlertKeys = []string{
	alertKeyPeopleEaterSoft,
	alertKeyPeopleEaterUnreachable,
}

// peopleEaterAlertKey returns the stable key for one line of Evaluate's
// answer, and false for a line no key names.
func peopleEaterAlertKey(line string) (string, bool) {
	switch {
	case peopleeater.IsSoft(line):
		return alertKeyPeopleEaterSoft, true
	case peopleeater.IsUnreachable(line):
		return alertKeyPeopleEaterUnreachable, true
	}
	return "", false
}

// raisePeopleEaterAlerts files each line under its stable key and returns the
// keys it filed; a line no key names is reported, never filed under a key
// derived from the line, and a refused filing leaves its key out of the map.
// It does not share raiseDeepSeekBalanceAlerts's loop: that one records the key
// before the call, so a refused filing would still read as raised (gt-og6wag).
func (d *Daemon) raisePeopleEaterAlerts(ctx context.Context, lines []string) (map[string]bool, error) {
	filed := make(map[string]bool, len(lines))
	var err error
	for _, line := range lines {
		key, ok := peopleEaterAlertKey(line)
		if !ok {
			err = errors.Join(err, fmt.Errorf("no alert key names the people-eater alert %q, so it was not filed", line))
			continue
		}
		if e := d.escalateAlertCtx(ctx, key, peopleEaterPatrol, line); e != nil {
			err = errors.Join(err, fmt.Errorf("filing the %s alert: %w", key, e))
			continue
		}
		filed[key] = true
	}
	return filed, err
}
