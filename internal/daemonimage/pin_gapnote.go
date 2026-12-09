package daemonimage

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// InputListGapNoteMarker is the stable text the daemon's pair check reads in the
// images job log for a devops directory the pin's input list lacks.
const InputListGapNoteMarker = "devops input list lacks directories the build imports"

// gapName is what a gap directory and its importer must match: the daemon
// splits the note's list on ", " and cuts each piece at " (imported by ", so a
// name holding anything else would not read back.
var gapName = regexp.MustCompile(`^[A-Za-z0-9._/+-]+$`)

// inputGapNote returns the one note that names every directory the walk found
// outside the devops input list, its first importer, and the file to update,
// counting the walk's find with the static list instead of refusing the pin. It
// refuses an empty gap list and a directory or importer outside gapName, so a
// note the daemon cannot read back is never written. Its caller is
// checkPinAgainstMain, wired by the last bead of this chain; the daemon reads
// InputListGapNoteMarker (gt-tgn3sv), splitting the list on ", " and cutting
// each piece at " (imported by ".
func inputGapNote(pin Pin, gaps []importGap) (string, error) {
	if len(gaps) == 0 {
		return "", errors.New("pin-drift guard: no gaps to note")
	}
	seen := make(map[string]bool, len(gaps))
	named := make([]string, 0, len(gaps))
	for _, gap := range gaps {
		if !gapName.MatchString(gap.Dir) {
			return "", fmt.Errorf("pin-drift guard: gap directory %q holds a character outside the note's allowed set", gap.Dir)
		}
		if !gapName.MatchString(gap.Importer) {
			return "", fmt.Errorf("pin-drift guard: gap importer %q holds a character outside the note's allowed set", gap.Importer)
		}
		if seen[gap.Dir] {
			continue
		}
		seen[gap.Dir] = true
		named = append(named, gap.Dir+" (imported by "+gap.Importer+")")
	}
	return "pin-drift guard: rig " + pin.Name + " pin " + short(pin.Commit) + ": " + InputListGapNoteMarker + ": " + strings.Join(named, ", ") + "; counted with the static list; add them to devopsInputPaths in internal/daemonimage/pin_inputs.go", nil
}
