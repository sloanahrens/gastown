package daemonimage

import (
	"fmt"
	"strings"
)

// InputListGapNoteMarker is the stable text the daemon's pair check reads in the
// images job logs for a devops directory the pin's input list lacks.
const InputListGapNoteMarker = "devops input list lacks directories the build imports"

// inputGapNote names each gap directory once, with the first importer the walk
// reached it from, then the file to update. Its caller, checkPinAgainstMain, is
// wired by the last bead of this chain; the daemon reads InputListGapNoteMarker.
func inputGapNote(pin Pin, gaps []importGap) string {
	seen := make(map[string]bool, len(gaps))
	var named []string
	for _, gap := range gaps {
		if seen[gap.Dir] {
			continue
		}
		seen[gap.Dir] = true
		named = append(named, fmt.Sprintf("%s (imported by %s)", gap.Dir, gap.Importer))
	}
	return fmt.Sprintf("pin-drift guard: rig %s pin %s: %s: %s; counted with the static list; add them to devopsInputPaths in internal/daemonimage/pin_inputs.go", pin.Name, short(pin.Commit), InputListGapNoteMarker, strings.Join(named, ", "))
}
