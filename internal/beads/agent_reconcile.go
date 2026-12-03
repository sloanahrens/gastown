package beads

import (
	"time"
)

// ParseIssueTime parses a timestamp string as issued by bd/Dolt, trying
// RFC3339Nano then RFC3339. An unparseable or empty value returns the zero
// time, which loses every recency comparison — the safer default when we
// can't tell.
//
// RFC3339Nano is tried first because bd-issued timestamps can carry
// fractional seconds, which plain RFC3339 rejects. Callers use this to gate
// recovery paths, so a format mismatch that returned an error (instead of
// the zero time) would silently disable them.
func ParseIssueTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	return time.Time{}
}
