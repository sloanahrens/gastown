package done

import (
	"errors"
	"fmt"
	"io/fs"

	"github.com/steveyegge/gastown/internal/outbox"
)

// WriteSubmittedResult writes sub into the result.json bytes read through read
// — an absent file is an empty result — and lands them through write, returning
// an error and writing nothing when the file cannot be read, does not validate,
// the encoded result would not validate, or the write fails.
func WriteSubmittedResult(read func() ([]byte, error), write func([]byte) error, beadID string, sub outbox.Submission) error {
	raw, err := read()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the outbox result cannot be read, so no submission is written: %w", err)
	}
	var existing outbox.Result
	if len(raw) > 0 {
		if existing, err = outbox.Validate(raw, nil, beadID); err != nil {
			return fmt.Errorf("the outbox result does not validate, so no submission is written: %w", err)
		}
	}
	next := outbox.Encode(beadID, submittedAfterPush(existing, sub.Branch, sub.Head, sub.Target, sub.SubmittedAt))
	// The host validates the whole outbox at seat end, so a result it would
	// refuse is refused here, while the seat can still report the failure.
	if _, err := outbox.Validate(next, nil, beadID); err != nil {
		return fmt.Errorf("the submitted result does not validate, so it is not written: %w", err)
	}
	if err := write(next); err != nil {
		return fmt.Errorf("the submitted result cannot be written: %w", err)
	}
	return nil
}
