package imagelog

import (
	"fmt"
	"strings"
	"time"
)

// BuildTime is one image build's own time, from its first line to its last stamped DONE.
type BuildTime struct {
	Image string
	Time  time.Duration
}

// BuildTimes answers each image build's own time, one entry per block of
// Blocks in log order; a block that Blocks refuses, that has no timestamp on
// its first line, or whose DONE lines carry no timestamp is an error.
func BuildTimes(log string) ([]BuildTime, error) {
	blocks, err := Blocks(log)
	if err != nil {
		return nil, err
	}
	times := make([]BuildTime, 0, len(blocks))
	for _, b := range blocks {
		start := b.Lines[0]
		var end time.Time
		for _, l := range b.Lines {
			if _, rest, ok := event(l.Text); ok && strings.HasPrefix(rest, "DONE") && !l.Stamp.IsZero() {
				end = l.Stamp
			}
		}
		switch {
		case start.Stamp.IsZero():
			return nil, fmt.Errorf("imagelog: line %d: the build of %s starts with no readable timestamp", start.Num, b.Image)
		case end.IsZero():
			return nil, fmt.Errorf("imagelog: %s: the build has no DONE line with a readable timestamp", b.Image)
		}
		times = append(times, BuildTime{Image: b.Image, Time: end.Sub(start.Stamp)})
	}
	return times, nil
}
