package session

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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

// saveSeatDenials writes rec's denial lines into the seat's transcript archive
// as <session>-<UTC time>-denials.log, so they age out with its transcripts. A
// log with no denial line writes nothing and makes no directory. A failed read,
// mkdir or write is returned naming the sandbox; a failed prune is only warned.
func (b *openshellBackend) saveSeatDenials(rec SandboxRecord) error {
	lines, err := b.seatDenialLines(rec)
	if err != nil {
		return err
	}
	if lines == "" {
		return nil
	}
	// seatDenialLines answers only for a plain rig, polecat and session, so the
	// name below holds no path separator.
	dir := SandboxTranscriptArchiveDir(b.townRoot, rec.Rig, rec.Polecat)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("sandbox %s: creating the denial archive directory failed: %w", rec.Session, err)
	}
	now := b.clock()
	name := rec.Session + "-" + now.UTC().Format("20060102T150405Z") + "-denials.log"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(lines), 0o644); err != nil {
		return fmt.Errorf("sandbox %s: writing its denial lines to the archive failed: %w", rec.Session, err)
	}
	// The denial lines share the transcript archive, so it is pruned by age and
	// size here exactly as saveSeatTranscripts prunes it.
	archiveRoot := filepath.Dir(filepath.Dir(dir))
	if err := pruneTranscriptArchiveWith(b.archiveFSOrReal(), archiveRoot, now, sandboxTranscriptKeep, sandboxTranscriptArchiveCap); err != nil {
		b.warn("sandbox %s: pruning the transcript archive failed: %v", rec.Session, err)
	}
	return nil
}
