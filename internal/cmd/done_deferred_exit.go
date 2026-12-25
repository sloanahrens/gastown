package cmd

import (
	"io"
	"path/filepath"
	"strings"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/outbox"
)

// writeDeferredExitOutboxResult records a file-mode seat's deliberate gt done
// --status DEFERRED with no findings, under the submit lock.
func (v *beadVerbs) writeDeferredExitOutboxResult(seat *seatOutbox) error {
	return v.writeDeferredExitOutboxResultWithFindings(seat, nil, io.Discard)
}

// writeDeferredExitOutboxResultWithFindings is writeDeferredExitOutboxResult
// through done.WriteDeferredExitResultWithFindings, the cleaned findings
// appended to those held and the warnings on warn.
func (v *beadVerbs) writeDeferredExitOutboxResultWithFindings(seat *seatOutbox, findings []string, warn io.Writer) error {
	return v.writeOutboxFile(seat, "deferring", outbox.ResultFile, func(fsys outboxFS) ([]byte, error) {
		var next []byte
		err := done.WriteDeferredExitResultWithFindings(func() ([]byte, error) {
			return fsys.ReadFile(filepath.Join(seat.dir, outbox.ResultFile))
		}, func(data []byte) error { next = data; return nil }, seat.beadID, findings, warn)
		return next, err
	})
}

// writeEscalatedExitOutboxResult records a file-mode seat's gt done --status
// ESCALATED with findings under the submit lock, in one write: the findings, and
// escalation when result.json holds none (gt-6wmifx).
func (v *beadVerbs) writeEscalatedExitOutboxResult(seat *seatOutbox, escalation string, findings []string, warn io.Writer) error {
	return v.writeOutboxFile(seat, "escalating", outbox.ResultFile, func(fsys outboxFS) ([]byte, error) {
		var next []byte
		err := done.WriteExitResultWithFindings(func() ([]byte, error) {
			return fsys.ReadFile(filepath.Join(seat.dir, outbox.ResultFile))
		}, func(data []byte) error { next = data; return nil }, seat.beadID, escalation, findings, warn)
		return next, err
	})
}

// escalatedExitRequest is the request raised for a seat that exited ESCALATED
// without gt escalate: high severity, then the findings the seat met, one per
// line, under a "Findings:" heading that is added only when a finding follows
// it. It is built with escalationRequestText, as gt escalate builds its own.
func escalatedExitRequest(findings []string) string {
	text := escalationRequestText("The seat exited ESCALATED without gt escalate, so it asked for a human and raised no escalation of its own.", config.SeverityHigh, "")
	var lines []string
	for _, finding := range findings {
		if clean := sanitizeDoneFinding(finding); clean != "" {
			lines = append(lines, "- "+clean)
		}
	}
	if len(lines) > 0 {
		text += "\nFindings:\n" + strings.Join(lines, "\n")
	}
	return text
}
