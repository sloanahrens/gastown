package hostload

import (
	"strconv"
	"strings"
	"time"
)

// EgressResult is one outbound connect attempt: the host dialed, how long the connect took, and the error it failed with, if any (gt-tvpeqt).
type EgressResult struct {
	Addr string
	Took time.Duration
	Err  error
}

// EgressLine renders now as RFC3339, then each result as addr=ms in the given order or addr=err for a failed dial, and '-' when there are none.
func EgressLine(now time.Time, results []EgressResult) string {
	parts := []string{now.Format(time.RFC3339)}
	for _, r := range results {
		if r.Err != nil {
			parts = append(parts, r.Addr+"=err")
			continue
		}
		parts = append(parts, r.Addr+"="+strconv.FormatInt(r.Took.Milliseconds(), 10)+"ms")
	}
	if len(results) == 0 {
		parts = append(parts, "-")
	}
	return strings.Join(parts, " ")
}
