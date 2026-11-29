package daemon

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// oldestCommitTime answers the smallest committer time in git log --format=%ct
// output, one unix second per line, blank lines ignored (gt-hjzqdt). A non-number
// line and output with no time are errors that never quote the output.
func oldestCommitTime(out []byte) (time.Time, error) {
	var times []int64
	for i, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		sec, err := strconv.ParseInt(line, 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("image pins oldest commit time: git log line %d is not a unix time in seconds", i+1)
		}
		times = append(times, sec)
	}
	if len(times) == 0 {
		return time.Time{}, errors.New("image pins oldest commit time: git log answered no committer time")
	}
	return time.Unix(min(times...), 0), nil
}
