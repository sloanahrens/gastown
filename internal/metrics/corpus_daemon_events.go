package metrics

import (
	"fmt"
	"strings"
	"time"
)

// buildDaemonEventsTable is the daemon events table: one row per daemon log line daemonEventRow recognizes,
// in the log's order. The log is read in time.Local, the zone the daemon wrote it in, since the daemon and
// the analysis share a process. A missing log is an error naming the file.
func buildDaemonEventsTable(env Env) ([]string, []Row, error) {
	path := daemonLogPath(env.Town)
	data, err := env.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("daemon events %s: %w", path, err)
	}
	var rows []Row
	for _, line := range strings.Split(string(data), "\n") {
		if row, ok := daemonEventRow(line, time.Local); ok {
			rows = append(rows, row)
		}
	}
	return daemonEventsHeader(), rows, nil
}

// publishCorpusDaemonEvents publishes the daemon events table into dir as daemon-events.csv.
func publishCorpusDaemonEvents(env Env, dir string) error {
	return publishCorpusBuilt(dir, "daemon-events.csv", func() ([]string, []Row, error) { return buildDaemonEventsTable(env) })
}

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
