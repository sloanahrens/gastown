package imagelog

import (
	"fmt"
	"time"
)

// Times is an images job's timing: its total time, from its first readable
// timestamp to its last, and the time before its first build began.
type Times struct {
	Total       time.Duration
	BeforeBuild time.Duration
}

// JobTimes reads a job log's timing. A line without a readable timestamp is
// skipped; a log with no readable timestamp, a log with no build, or a first
// build whose line has no timestamp is an error.
func JobTimes(log string) (Times, error) {
	var first, last time.Time
	seen := false
	for _, l := range readLines(log) {
		if l.Stamp.IsZero() {
			continue
		}
		if !seen {
			first, seen = l.Stamp, true
		}
		last = l.Stamp
	}
	if !seen {
		return Times{}, fmt.Errorf("imagelog: the log has no readable timestamp, so its job has no time")
	}
	blocks, err := Blocks(log)
	if err != nil {
		return Times{}, err
	}
	start := blocks[0].Lines[0]
	if start.Stamp.IsZero() {
		return Times{}, fmt.Errorf("imagelog: line %d: the first build's line has no readable timestamp", start.Num)
	}
	return Times{Total: last.Sub(first), BeforeBuild: start.Stamp.Sub(first)}, nil
}
