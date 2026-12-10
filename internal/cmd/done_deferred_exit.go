package cmd

import (
	"path/filepath"

	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/outbox"
)

// writeDeferredExitOutboxResult records a file-mode seat's deliberate gt done
// --status DEFERRED through done.WriteDeferredExitResult, under the submit lock.
func (v *beadVerbs) writeDeferredExitOutboxResult(seat *seatOutbox) error {
	return v.writeOutboxFile(seat, "deferring", outbox.ResultFile, func(fsys outboxFS) ([]byte, error) {
		var next []byte
		err := done.WriteDeferredExitResult(func() ([]byte, error) {
			return fsys.ReadFile(filepath.Join(seat.dir, outbox.ResultFile))
		}, func(data []byte) error { next = data; return nil }, seat.beadID)
		return next, err
	})
}
