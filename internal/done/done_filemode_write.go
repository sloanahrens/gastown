package done

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// maxFindings and maxFindingBytes repeat the outbox's unexported caps, so an
// appended finding still validates.
const maxFindings, maxFindingBytes = 5, 2 << 10

// WriteSubmittedResult writes sub into the result.json bytes read through read
// — an absent file is an empty result — and lands them through write, returning
// an error and writing nothing when the file cannot be read, does not validate,
// the encoded result would not validate, or the write fails.
func WriteSubmittedResult(read func() ([]byte, error), write func([]byte) error, beadID string, sub outbox.Submission) error {
	return WriteSubmittedResultWithFindings(read, write, beadID, sub, nil, io.Discard)
}

// WriteSubmittedResultWithFindings is WriteSubmittedResult with findings
// appended after those already held, within the outbox's limits: an empty one
// or one past the count cap is dropped with a warning on warn, and one over the
// byte cap is cut on a rune boundary. A finding never blocks the submission.
func WriteSubmittedResultWithFindings(read func() ([]byte, error), write func([]byte) error, beadID string, sub outbox.Submission, findings []string, warn io.Writer) error {
	return WriteSubmittedResultWithTicks(read, write, beadID, sub, findings, "", warn)
}

// WriteSubmittedResultWithTicks is WriteSubmittedResultWithFindings with the boxes
// taskText shows ticked added to the ticked boxes already held.
func WriteSubmittedResultWithTicks(read func() ([]byte, error), write func([]byte) error, beadID string, sub outbox.Submission, findings []string, taskText string, warn io.Writer) error {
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
	next := submittedAfterPush(existing, sub.Branch, sub.Head, sub.Target, sub.SubmittedAt)
	next.Findings = appendFindings(next.Findings, findings, warn)
	// The union is sorted and de-duplicated, since the host refuses a repeated index.
	next.Ticked = slices.Compact(slices.Sorted(slices.Values(slices.Concat(next.Ticked, TaskTicks(taskText)))))
	encoded := outbox.Encode(beadID, next)
	// The host validates the whole outbox at seat end, so a result it would
	// refuse is refused here, while the seat can still report the failure.
	if _, err := outbox.Validate(encoded, nil, beadID); err != nil {
		return fmt.Errorf("the submitted result does not validate, so it is not written: %w", err)
	}
	if err := write(encoded); err != nil {
		return fmt.Errorf("the submitted result cannot be written: %w", err)
	}
	return nil
}

// TaskTicks returns the zero-based indexes of the boxes taskText shows ticked, or
// nil when it shows none or does not parse, since the box check refuses that text.
func TaskTicks(taskText string) (ticks []int) {
	boxes, err := taskfile.ParseBoxes(taskText)
	if err != nil {
		return nil
	}
	for i, box := range boxes {
		if box.Ticked {
			ticks = append(ticks, i)
		}
	}
	return ticks
}

// appendFindings returns held followed by the findings the caps allow, warning
// on each empty or dropped one with its zero-based index among findings.
func appendFindings(held, findings []string, warn io.Writer) []string {
	for i, finding := range findings {
		if finding == "" {
			fmt.Fprintf(warn, "the finding at position %d is empty, so it is not recorded\n", i)
			continue
		}
		if len(held) >= maxFindings {
			fmt.Fprintf(warn, "the finding at position %d is past the outbox's %d-finding limit, so it is not recorded\n", i, maxFindings)
			continue
		}
		// The encoder replaces invalid UTF-8 with U+FFFD, which can push a
		// finding past the byte cap Validate then refuses.
		held = append(held, cutFinding(strings.ToValidUTF8(finding, string(utf8.RuneError)), maxFindingBytes))
	}
	return held
}

// cutFinding returns finding when it fits in limit bytes, else its longest valid prefix that fits.
func cutFinding(finding string, limit int) string {
	if len(finding) <= limit {
		return finding
	}
	for !utf8.ValidString(finding[:limit]) {
		limit--
	}
	return finding[:limit]
}
