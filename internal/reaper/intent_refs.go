package reaper

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/steveyegge/gastown/internal/intent"
)

// IntentWorkBeads returns the work bead ids the seats' intent records name: the
// bead a sling started the seat's session on (slung_bead) and the work waiting
// to land (work_bead, set at gt done). Together these cover a live seat's hooked
// wisp and its submitted one, the coverage the agent bead's hook_bead gave
// before the reaper stopped reading agent beads (gt-umr7e0). A slung bead stays
// named after the turn ends, until the seat's next sling replaces it, because an
// escalated or deferred seat still holds it; that keeps at most one bead per
// seat record from the sweep. It reads the
// records under <townRoot>/.runtime/agents at the two levels seats live at, town
// and rig. An absent agents directory is an empty set; any other listing or
// record error returns an error, so no caller acts on a partial set.
func IntentWorkBeads(townRoot string) (map[string]struct{}, error) {
	base := filepath.Join(townRoot, ".runtime", "agents")
	beads := map[string]struct{}{}
	dirs := []string{base}
	for len(dirs) > 0 {
		dir := dirs[0]
		dirs = dirs[1:]
		entries, err := os.ReadDir(dir)
		if err != nil {
			if dir == base && os.IsNotExist(err) {
				return beads, nil
			}
			return nil, fmt.Errorf("listing intent records %q: %w", dir, err)
		}
		for _, e := range entries {
			switch {
			case e.IsDir() && dir == base:
				dirs = append(dirs, filepath.Join(dir, e.Name()))
			case strings.HasSuffix(e.Name(), ".json"):
				rec, err := intent.ReadPath(filepath.Join(dir, e.Name()))
				if err != nil {
					return nil, err
				}
				if rec.SlungBead != "" {
					beads[rec.SlungBead] = struct{}{}
				}
				if rec.WorkBead != "" {
					beads[rec.WorkBead] = struct{}{}
				}
			}
		}
	}
	return beads, nil
}
