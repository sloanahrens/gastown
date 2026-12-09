package daemonimage

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// InputListGapNoteMarker is the stable text the daemon's pair check reads in the
// images job logs for a devops directory the pin's input list lacks.
const InputListGapNoteMarker = "devops input list lacks directories the build imports"

// gapName is the character set a gap directory and importer may hold: a Go
// import path cannot hold anything else, and the daemon splits the note's list
// on ", " and cuts each piece at " (imported by ", so anything more would not
// read back.
var gapName = regexp.MustCompile(`^[A-Za-z0-9._/+-]+$`)

// inputGapNote names each gap directory once, with the first importer the walk
// reached it from, then the file to update. It refuses a directory or importer
// outside gapName, and an empty gap list, so a note that would not read back
// exactly is never written. Its caller, checkPinAgainstMain, is wired by the
// last bead of this chain; the daemon reads InputListGapNoteMarker (gt-tgn3sv),
// splitting the list on ", " and cutting each piece at " (imported by ".
func inputGapNote(pin Pin, gaps []importGap) (string, error) {
	if len(gaps) == 0 {
		return "", errors.New("pin-drift guard: no gaps to note")
	}
	seen := make(map[string]bool, len(gaps))
	var named []string
	for _, gap := range gaps {
		if !gapName.MatchString(gap.Dir) {
			return "", fmt.Errorf("pin-drift guard: gap directory %q is not in [A-Za-z0-9._/+-]", gap.Dir)
		}
		if !gapName.MatchString(gap.Importer) {
			return "", fmt.Errorf("pin-drift guard: gap importer %q is not in [A-Za-z0-9._/+-]", gap.Importer)
		}
		if seen[gap.Dir] {
			continue
		}
		seen[gap.Dir] = true
		named = append(named, fmt.Sprintf("%s (imported by %s)", gap.Dir, gap.Importer))
	}
	return fmt.Sprintf("pin-drift guard: rig %s pin %s: %s: %s; counted with the static list; add them to devopsInputPaths in internal/daemonimage/pin_inputs.go", pin.Name, short(pin.Commit), InputListGapNoteMarker, strings.Join(named, ", ")), nil
}
