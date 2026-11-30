package done

import (
	"errors"
	"fmt"
	"io/fs"

	"github.com/steveyegge/gastown/internal/outbox"
)

// SubmitAfterPush runs push once. On success it runs write and returns its
// error. A failed push writes the deferred result through the optional
// writeDeferred and returns the push error, joined with a deferred write that
// fails; a caller with no outbox passes none and gets the push error alone.
func SubmitAfterPush(push, write func() error, writeDeferred ...func(pushErr error) error) error {
	if err := push(); err != nil {
		if len(writeDeferred) == 0 {
			return err
		}
		if deferredErr := writeDeferred[0](err); deferredErr != nil {
			return errors.Join(err, deferredErr)
		}
		return err
	}
	return write()
}

// WriteDeferredResult writes pushErr's deferred result into the result.json
// bytes read through read and lands them through write; an absent file is an
// empty result. A result that cannot be read, does not validate or cannot be
// written is refused, and nothing is written.
func WriteDeferredResult(read func() ([]byte, error), write func([]byte) error, beadID string, pushErr error) error {
	raw, err := read()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the outbox result cannot be read, so no deferred result is written: %w", err)
	}
	var existing outbox.Result
	if len(raw) > 0 {
		if existing, err = outbox.Validate(raw, nil, beadID); err != nil {
			return fmt.Errorf("the outbox result does not validate, so no deferred result is written: %w", err)
		}
	}
	// The host validates the whole outbox at seat end, so a result it would
	// refuse is refused here, while the seat can still report the failure.
	next := outbox.Encode(beadID, deferredAfterFailedPush(existing, pushErr))
	if _, err := outbox.Validate(next, nil, beadID); err != nil {
		return fmt.Errorf("the deferred result does not validate, so it is not written: %w", err)
	}
	if err := write(next); err != nil {
		return fmt.Errorf("the deferred result cannot be written: %w", err)
	}
	return nil
}
