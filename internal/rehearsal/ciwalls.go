package rehearsal

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// CIWalls returns the CI wall in seconds of every stages line of one of ids
// stamped in [start, end). Every attempt counts, failed ones included. A ci
// part that is skipped or missing adds no wall; a wall that is not a duration
// returns an error naming the line, cut to maxLineBytes.
//
// A window with no stamped line inside it returns an error: the log did not
// cover the window, and no walls would read as a run with no CI.
func CIWalls(log io.Reader, ids []string, start, end time.Time) ([]float64, error) {
	loc := start.Location()
	var walls []float64
	covered := false
	r := bufio.NewReader(log)
	for {
		raw, err := r.ReadString('\n')
		line := strings.TrimRight(raw, "\r\n")
		if at, text, ok := splitStamp(line, loc); ok && !at.Before(start) && at.Before(end) {
			covered = true
			if strings.HasPrefix(text, "landing_worker: [land] ") {
				bead, stages, cutOK := strings.Cut(strings.TrimPrefix(text, "landing_worker: [land] "), ": stages: ")
				if cutOK && slices.Contains(ids, bead) {
					wall, has, werr := ciWall(stages, line)
					if werr != nil {
						return nil, werr
					} else if has {
						walls = append(walls, wall)
					}
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("read daemon log: %w", err)
		}
	}
	if !covered {
		return nil, fmt.Errorf("daemon log has no stamped line in [%s, %s): the log does not cover the window",
			start.Format(stamp), end.Format(stamp))
	}
	return walls, nil
}

// ciWall reads the ci stage's wall in seconds from the stages parts; ok is
// false when the stages carry no ci part or name it skipped.
func ciWall(stages, line string) (wall float64, ok bool, err error) {
	for _, part := range strings.Split(stages, ", ") {
		name, rest, _ := strings.Cut(part, " ")
		if name != "ci" {
			continue
		}
		if strings.HasPrefix(rest, "skipped (") {
			return 0, false, nil
		}
		tok, _, _ := strings.Cut(rest, " ")
		secs, good := WallSeconds(tok)
		if !good {
			return 0, false, fmt.Errorf("stages line has a bad ci wall %q: %s", tok, cut(line))
		}
		return secs, true, nil
	}
	return 0, false, nil
}
