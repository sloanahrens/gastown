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
	oldest, found := int64(0), false
	for i, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		sec, err := strconv.ParseInt(line, 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("image pins oldest commit time: git log line %d is not a unix time in seconds", i+1)
		}
		if !found || sec < oldest {
			oldest, found = sec, true
		}
	}
	if !found {
		return time.Time{}, errors.New("image pins oldest commit time: git log answered no committer time")
	}
	return time.Unix(oldest, 0), nil
}
