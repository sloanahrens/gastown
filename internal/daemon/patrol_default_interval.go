package daemon

import (
	"time"

	"github.com/steveyegge/gastown/internal/config"
)

// PatrolDefaultInterval is the interval a self-timed patrol runs at when its
// config block names none. It reads each patrol's own constant; false means
// the name is not in the table or its default does not parse.
func PatrolDefaultInterval(name string) (time.Duration, bool) {
	switch name {
	case "reconciler":
		return config.DefaultReconcilerInterval, true
	case "image_pins":
		return defaultImagePinsInterval, true
	case "om_lessons":
		return parsePatrolDefault(config.OmLessonsDefaultInterval)
	case "events_prune":
		return defaultEventsPruneInterval, true
	case "git_hygiene":
		return defaultGitHygieneInterval, true
	case "outbox_poll":
		return parsePatrolDefault(config.OutboxPollDefaultInterval)
	}
	return 0, false
}

// parsePatrolDefault reads a duration-string default; a bad one is false.
func parsePatrolDefault(s string) (time.Duration, bool) {
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, false
	}
	return d, true
}
