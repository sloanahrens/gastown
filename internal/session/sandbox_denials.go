package session

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// sandboxDenialLines returns the denial lines of a sandbox log in the order
// they appear, each ending in a newline, and the empty string when none match.
//
// A line is a denial when it holds "[OCSF" and also holds "] DENIED " or
// "] BLOCKED ", as openshell logs print them:
//
//	[1775014132.690] [sandbox] [OCSF ] [ocsf] NET:OPEN [MED] DENIED /usr/bin/curl(64) -> httpbin.org:443 [policy:- engine:opa]
//
// A line that mentions DENIED without the OCSF shape is not a denial.
func sandboxDenialLines(log string) string {
	var b strings.Builder
	for _, line := range strings.Split(log, "\n") {
		if !strings.Contains(line, "[OCSF") {
			continue
		}
		if !strings.Contains(line, "] DENIED ") && !strings.Contains(line, "] BLOCKED ") {
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

// seatDenialTimeout bounds the logs read; seatDenialWindow is its span when the record has no creation time.
const (
	seatDenialTimeout = 30 * time.Second
	seatDenialWindow  = 24 * time.Hour
)

// seatDenialLines reads rec's sandbox log and returns the denial lines in it, in
// log order, as sandboxDenialLines picks them.
//
// A record naming no plain rig, polecat or session reads nothing and returns the
// empty string and nil. The read starts at the record's creation time, or a day
// back when it is zero. A sandbox that is already gone returns the empty string
// and nil; any other read failure is returned naming the sandbox, without the
// log's text, which the CLI error does not carry.
func (b *openshellBackend) seatDenialLines(rec SandboxRecord) (string, error) {
	if !plainPathName(rec.Rig) || !plainPathName(rec.Polecat) || !plainPathName(rec.Session) {
		return "", nil
	}
	since := seatDenialWindow
	if !rec.CreatedAt.IsZero() {
		since = b.clock().Sub(rec.CreatedAt)
	}
	ctx, cancel := context.WithTimeout(context.Background(), seatDenialTimeout)
	defer cancel()
	log, err := b.cli.Logs(ctx, rec.Session, since)
	if isSandboxNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("sandbox %s: reading its denial lines: %w", rec.Session, err)
	}
	return sandboxDenialLines(log), nil
}
