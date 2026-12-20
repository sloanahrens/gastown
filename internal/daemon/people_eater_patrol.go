package daemon

import "github.com/steveyegge/gastown/internal/peopleeater"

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
