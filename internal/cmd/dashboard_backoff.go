package cmd

import (
	"sort"
	"sync"

	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/landings"
)

// dashBackoff reads every rig's landing backoff snapshot and turns each bead
// the landing worker parked into a Landings row. A landing that was parked
// after repeated failures was otherwise visible only in daemon.log
// (gt-fn9e6.44).
type dashBackoff struct {
	townRoot string

	mu     sync.Mutex
	stamps map[string]fileStamp
	rows   []dashboard.LandingRow
}

func newDashBackoff(townRoot string) *dashBackoff {
	return &dashBackoff{townRoot: townRoot, stamps: map[string]fileStamp{}}
}

// get returns one row per parked landing, re-reading only the files whose
// size or modification time moved.
func (b *dashBackoff) get() []dashboard.LandingRow {
	b.mu.Lock()
	defer b.mu.Unlock()
	rigs, _ := knownRigNames(b.townRoot)
	changed := false
	next := make(map[string]fileStamp, len(rigs))
	for _, rig := range rigs {
		path, err := landings.BackoffPath(b.townRoot, rig)
		if err != nil {
			continue
		}
		st, _ := stampFile(path)
		next[path] = st
		if old, ok := b.stamps[path]; !ok || old != st {
			changed = true
		}
	}
	if !changed {
		return b.rows
	}
	var rows []dashboard.LandingRow
	for _, rig := range rigs {
		path, err := landings.BackoffPath(b.townRoot, rig)
		if err != nil {
			continue
		}
		snap, err := landings.ReadBackoff(path)
		if err != nil {
			// A snapshot that cannot be read is not a landing in trouble; the
			// rows it would have contributed are missing, not wrong.
			continue
		}
		rows = append(rows, backoffRows(rig, snap)...)
	}
	b.rows, b.stamps = rows, next
	return b.rows
}

// backoffRows is one rig's snapshot as Landings rows, newest failure first.
func backoffRows(rig string, snap landings.BackoffState) []dashboard.LandingRow {
	rows := make([]dashboard.LandingRow, 0, len(snap.Beads))
	for _, b := range snap.Beads {
		row := dashboard.LandingRow{
			At: snap.At, Bead: b.Bead, Rig: rig, Outcome: "backoff",
			Stage: b.Stage, Failures: b.Failures, Detail: b.Error,
		}
		if !b.NextTry.IsZero() {
			next := b.NextTry
			row.NextTry = &next
		}
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].At.After(rows[j].At) })
	return rows
}

// withBackoffRows puts the landings that are parked in backoff above the
// day's rows, like the ones running now: a landing that is not clearing is
// not one of the day's results either. It names each bead's title the way the
// rows it joins are named, and its submitter the way a rejected row's is: a
// parked landing is one the worker stopped retrying until the cause is fixed,
// and the branch it was submitted on is on the submission record, not on the
// bead (gt-gclus).
func withBackoffRows(rows, backoff []dashboard.LandingRow, title, who func(rig, bead string) string) []dashboard.LandingRow {
	if len(backoff) == 0 {
		return rows
	}
	out := make([]dashboard.LandingRow, 0, len(backoff)+len(rows))
	for _, row := range backoff {
		if title != nil {
			row.Title = title(row.Rig, row.Bead)
		}
		// The lookup fills the By of a row that names no one; a row that
		// already carries a name keeps it, since that name came from a closer
		// record than the submission log (gt-gclus).
		if row.Polecat == "" {
			row.Polecat = landingName(who, row.Rig, row.Bead)
		}
		out = append(out, row)
	}
	return append(out, rows...)
}
