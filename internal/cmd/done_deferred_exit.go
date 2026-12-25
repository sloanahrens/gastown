package cmd

import (
	"io"
	"path/filepath"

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
