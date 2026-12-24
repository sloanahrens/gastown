package daemon

import (
	"fmt"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/land"
)

// keptRejectionTextMax bounds a rejection alert's text, so one long refusal
// reason cannot swell a line of the events file.
const keptRejectionTextMax = 300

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

// keepRejection keeps the refusal a rig's landing worker records as one warn
// alert, keyed by the bead and the refusal kind, so the EVENTS feed holds it
// across restarts (gt-j8w2fk). It also appends one line to the town's rejections
// ledger, each time the hook runs, so a reader can count the refusals by kind.
// A refusal with no bead id keeps nothing: the alert would name no bead, so it
// is logged and dropped.
func (d *Daemon) keepRejection(w land.Work, rej land.Rejection) {
	if w.BeadID == "" {
		d.logger.Printf("daemon events: a landing rejection (%s) with no bead id is not kept", rej.Kind)
		return
	}
	now := d.clk().Now()
	kind := string(rej.Kind)
	ledger := land.TownRejectionsFile(d.config.TownRoot)
	rec := land.RejectionRecord{
		BeadID: w.BeadID,
		Rig:    w.Rig,
		Kind:   kind,
		Agent:  w.Agent,
		Branch: w.Branch,
		Head:   w.Head,
		At:     now.UTC(),
	}
	if err := ledger.Append(rec); err != nil {
		d.logger.Printf("daemon rejections: appending the %s rejection of %s to %s: %v", kind, w.BeadID, ledger.Path, err)
	}
	text := []rune(fmt.Sprintf("%s: rejected (%s): %s", w.BeadID, kind, rej.Reason))
	if len(text) > keptRejectionTextMax {
		text = text[:keptRejectionTextMax]
	}
	d.keepEvents([]dashboard.Alert{{
		ID:    fmt.Sprintf("reject-%s-%s-%d", w.BeadID, kind, now.UnixNano()),
		At:    now,
		Level: dashboard.LevelWarn,
		Key:   fmt.Sprintf("reject:%s:%s", w.BeadID, kind),
		Title: fmt.Sprintf("a landing was rejected (%s)", kind),
		Text:  string(text),
		Bead:  w.BeadID,
	}})
}
