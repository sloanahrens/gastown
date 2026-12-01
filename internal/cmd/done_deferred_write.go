package cmd

import (
	"path/filepath"

	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/outbox"
)

// writeDeferredOutboxResult records a file-mode seat's failed submit push as a
// deferred result. done.WriteDeferredResult composes it and writeOutboxFile
// lands it under the same lock and rename as the submitted result, so a death
// mid-write leaves the previous result.json.
func (v *beadVerbs) writeDeferredOutboxResult(seat *seatOutbox, pushErr error) error {
	return v.writeOutboxFile(seat, "deferring", outbox.ResultFile, func(fsys outboxFS) ([]byte, error) {
		var next []byte
		err := done.WriteDeferredResult(func() ([]byte, error) {
			return fsys.ReadFile(filepath.Join(seat.dir, outbox.ResultFile))
		}, func(data []byte) error { next = data; return nil }, seat.beadID, pushErr)
		return next, err
	})
}
