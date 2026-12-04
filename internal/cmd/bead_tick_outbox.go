package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// outboxTickIndex's refusals tell a miss, a repeated text and a ticked box apart.
var (
	errTickBoxNotFound      = errors.New("no acceptance box has that text")
	errTickBoxAmbiguous     = errors.New("more than one unticked acceptance box has that text")
	errTickBoxAlreadyTicked = errors.New("the acceptance box is already ticked")
)

// outboxTickIndex returns the index in boxes of the one unticked acceptance box
// text names, or -1 with a sentinel error. A box matches when its first line,
// trimmed, equals text trimmed: the rule renderBoxes renders by, so the index is
// the one result.json's ticked_boxes carries. Blank text matches no box.
func outboxTickIndex(boxes []taskfile.Box, text string) (int, error) {
	want := strings.TrimSpace(text)
	var unticked []int
	ticked := 0
	for i, box := range boxes {
		if want == "" || tickBoxFirstLine(box.Text) != want {
			continue
		}
		if box.Ticked {
			ticked++
		} else {
			unticked = append(unticked, i)
		}
	}
	switch {
	case len(unticked) == 1:
		return unticked[0], nil
	case len(unticked) > 1:
		return -1, fmt.Errorf("%w %q", errTickBoxAmbiguous, want)
	case ticked > 0:
		return -1, fmt.Errorf("%w: %q", errTickBoxAlreadyTicked, want)
	}
	if len(boxes) == 0 {
		return -1, fmt.Errorf("%w: there are no acceptance boxes", errTickBoxNotFound)
	}
	lines := make([]string, len(boxes))
	for i, box := range boxes {
		lines[i] = tickBoxFirstLine(box.Text)
	}
	return -1, fmt.Errorf("%w: the acceptance boxes are:\n  %s", errTickBoxNotFound, strings.Join(lines, "\n  "))
}

// tickBoxFirstLine is a box's text up to its first newline, trimmed: the
// first-line rule renderBoxes renders by.
func tickBoxFirstLine(text string) string {
	first, _, _ := strings.Cut(text, "\n")
	return strings.TrimSpace(first)
}

// tickToOutbox records one TASK.md acceptance box as ticked in a file-mode
// seat's outbox result.json and reaches for no bead, as noteToOutbox and
// updateToOutbox do for their verbs (gt-2cun08).
func (v *beadVerbs) tickToOutbox(seat *seatOutbox, id, box string) error {
	if err := ownBeadWrite(seat, "ticking", id); err != nil {
		return err
	}
	taskText, err := os.ReadFile(filepath.Join(filepath.Dir(seat.dir), "task", "TASK.md"))
	if err != nil {
		return fmt.Errorf("not ticking %s: its TASK.md cannot be read, so its acceptance boxes are unknown: %w", seat.beadID, err)
	}
	boxes, err := taskfile.ParseBoxes(string(taskText))
	if err != nil {
		return fmt.Errorf("not ticking %s: TASK.md's acceptance boxes cannot be read: %w", seat.beadID, err)
	}
	err = v.writeOutboxFile(seat, "ticking", outbox.ResultFile, func(fsys outboxFS) ([]byte, error) {
		return v.outboxResultWithTick(seat, boxes, box, fsys)
	})
	if errors.Is(err, errTickBoxAlreadyTicked) {
		_, err = fmt.Fprintf(v.out, "✓ %s already has %q ticked\n", id, box)
		return err
	}
	if err == nil {
		_, err = fmt.Fprintf(v.out, "✓ Ticked %q on %s (written to the outbox)\n", box, id)
	}
	return err
}

// outboxResultWithTick is the result.json a file-mode tick leaves: the file as
// it stands, with box's index added to Ticked once, in ascending order. A seat
// that has not ended has no result.json, so the one a tick starts is deferred,
// never done (gt-2cun08).
func (v *beadVerbs) outboxResultWithTick(seat *seatOutbox, boxes []taskfile.Box, box string, fsys outboxFS) ([]byte, error) {
	notes, err := readSeatOutboxFile(fsys, filepath.Join(seat.dir, outbox.NotesFile))
	if err != nil {
		return nil, fmt.Errorf("not ticking %s: its outbox notes cannot be read: %w", seat.beadID, err)
	}
	raw, err := readSeatOutboxFile(fsys, filepath.Join(seat.dir, outbox.ResultFile))
	if err != nil {
		return nil, fmt.Errorf("not ticking %s: its outbox result cannot be read: %w", seat.beadID, err)
	}
	existing := outbox.Result{Status: outbox.StatusDeferred}
	var next []byte
	if len(raw) > 0 {
		existing, err = outbox.Validate(raw, notes, seat.beadID)
	}
	if err == nil {
		boxes = tickBoxes(boxes, existing)
		// Mark the boxes result.json already ticks first, so a box that is
		// already ticked is not found again as an unticked one.
		for _, i := range existing.Ticked {
			if i >= 0 && i < len(boxes) {
				boxes[i].Ticked = true
			}
		}
		var idx int
		if idx, err = outboxTickIndex(boxes, box); err != nil {
			return nil, err
		}
		existing.Ticked = append(existing.Ticked, idx)
		sort.Ints(existing.Ticked)
		next = outbox.Encode(seat.beadID, existing)
		// The host validates result.json at seat end. Running the same rules now
		// refuses a tick the host would refuse while the seat can still report it.
		_, err = outbox.Validate(next, notes, seat.beadID)
	}
	if err != nil {
		return nil, fmt.Errorf("not ticking %s: the outbox result does not validate, so no tick is written: %w", seat.beadID, err)
	}
	return next, nil
}

// tickBoxes returns the boxes a tick's index counts: when result.json carries an
// acceptance replacement, that block's boxes, else the TASK.md boxes. The block
// is read from the same items untickedBoxes (internal/done) reads with
// beads.AcceptanceBoxes: AcceptanceItems keeps every item of that walk, so its
// boxed ones are AcceptanceBoxes' boxes in the same order, and an index a tick
// records is the index untickedBoxes reads back (gt-mo8pp0).
func tickBoxes(taskBoxes []taskfile.Box, r outbox.Result) []taskfile.Box {
	if r.Acceptance == nil {
		return taskBoxes
	}
	var boxes []taskfile.Box
	for _, item := range beads.AcceptanceItems(*r.Acceptance) {
		if item.Boxed {
			boxes = append(boxes, taskfile.Box{Text: item.Box, Ticked: item.Checked})
		}
	}
	return boxes
}
