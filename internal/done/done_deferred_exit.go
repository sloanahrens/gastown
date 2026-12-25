package done

import (
	"errors"
	"fmt"
	"io"
	"io/fs"

	"github.com/steveyegge/gastown/internal/outbox"
)

// WriteDeferredExitResult writes the result of a deliberate gt done --status
// DEFERRED, keeping every existing field; an unreadable, invalid or submitted one is refused.
func WriteDeferredExitResult(read func() ([]byte, error), write func([]byte) error, beadID string) error {
	return WriteDeferredExitResultWithFindings(read, write, beadID, nil, io.Discard)
}

// WriteDeferredExitResultWithFindings is WriteDeferredExitResult with findings
// appended after those held, within the outbox's limits. A finding never blocks the write.
func WriteDeferredExitResultWithFindings(read func() ([]byte, error), write func([]byte) error, beadID string, findings []string, warn io.Writer) error {
	return WriteExitResultWithFindings(read, write, beadID, "", findings, warn)
}

// WriteExitResultWithFindings is WriteDeferredExitResultWithFindings with
// escalation added when it is not empty and the result holds none: the request
// the host raises for a seat that exited without gt escalate, so the host does
// not release its bead as a plain deferral. A result that holds an escalation
// keeps it.
func WriteExitResultWithFindings(read func() ([]byte, error), write func([]byte) error, beadID, escalation string, findings []string, warn io.Writer) error {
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
	if existing.Submission != nil {
		return fmt.Errorf("%s already submitted branch %s, so it is not deferred", beadID, existing.Submission.Branch)
	}
	existing.Status = outbox.StatusDeferred
	existing.Findings = appendFindings(existing.Findings, findings, warn)
	if escalation != "" && existing.Escalation == nil {
		existing.Escalation = &outbox.Escalation{Text: escalation}
	}
	next := outbox.Encode(beadID, existing)
	// The host would refuse this result at seat end, so refuse it here too.
	if _, err := outbox.Validate(next, nil, beadID); err != nil {
		return fmt.Errorf("the deferred result does not validate, so it is not written: %w", err)
	}
	if err := write(next); err != nil {
		return fmt.Errorf("the deferred result cannot be written: %w", err)
	}
	return nil
}
