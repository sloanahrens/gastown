package daemon

import (
	"path/filepath"

	"github.com/steveyegge/gastown/internal/dashboard"
)

// keptEventsPath is the town's dashboard events file, under the gitignored
// .runtime directory so the alerts stay runtime state and not source.
func keptEventsPath(townRoot string) string {
	return filepath.Join(townRoot, ".runtime", "dashboard-events.jsonl")
}

// keepEvents appends alerts to the town's dashboard events file while holding the
// daemon's kept-events mutex, so concurrent calls fold their alerts into the same
// file one after another rather than read it at once and drop each other's alert.
// No alerts writes nothing; an append that fails is logged, because a lost alert
// must not stop the daemon's other work.
func (d *Daemon) keepEvents(alerts []dashboard.Alert) {
	if len(alerts) == 0 {
		return
	}
	d.keptEventsMu.Lock()
	defer d.keptEventsMu.Unlock()
	path := keptEventsPath(d.config.TownRoot)
	if err := dashboard.AppendEvents(path, alerts); err != nil {
		d.logger.Printf("daemon events: appending %d alert(s) to %s: %v", len(alerts), path, err)
	}
}
