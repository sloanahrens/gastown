package cmd

import (
	"errors"
	"fmt"
	"strings"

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
