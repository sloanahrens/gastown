package metrics

import "time"

// daemonEventsHeader is the daemon-events table's header, one column per field of a daemonEvent.
func daemonEventsHeader() []string {
	return []string{"ts", "kind", "rig", "bead", "detail"}
}

// daemonEventRow is one daemon log line as a row: its time is read in loc, the log's zone, and written
// in UTC. A line the parser does not recognize is no row. The rig, bead and detail cells pass plainCell,
// so a token with a character outside an id or enum is an empty cell.
func daemonEventRow(line string, loc *time.Location) (Row, bool) {
	ev, ok := parseDaemonEvent(line, loc)
	if !ok {
		return nil, false
	}
	return Row{"ts": ev.At.UTC().Format(time.RFC3339), "kind": ev.Kind, "rig": plainCell(ev.Rig), "bead": plainCell(ev.Bead), "detail": plainCell(ev.Detail)}, true
}
