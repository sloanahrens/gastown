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
// stamped in [start, end); every attempt counts, skipped or missing ci adds none, and a bad wall errors naming the line.
func CIWalls(log io.Reader, ids []string, start, end time.Time) ([]float64, error) {
	var walls []float64
	r := bufio.NewReader(log)
	for {
		raw, err := r.ReadString('\n')
		line := strings.TrimRight(raw, "\r\n")
		if at, text, ok := splitStamp(line, start.Location()); ok && !at.Before(start) && at.Before(end) &&
			strings.HasPrefix(text, "landing_worker: [land] ") {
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
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("read daemon log: %w", err)
		}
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
