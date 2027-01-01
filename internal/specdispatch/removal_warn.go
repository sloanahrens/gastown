package specdispatch

import (
	"fmt"
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/revertwaiver"
)

// removalWarnText is the WARN line; %s is the missing words.
const removalWarnText = "a removal bead says nothing of %s: say what each needs or that it does not apply (an edited test body must fail without the change; a runner leaving the daemon closure leaves docs/design/pod-engine.md; a manifest why cites no deleted file, and manifest.go is mirrored in deploy/daemon/town-state.yaml)"

// removalSays are the lower-case words a removal description must hold, in line order.
var removalSays = []string{"test bod", "pod-engine.md", "town-state.yaml"}

// removalWarnings returns the one WARN line a deletes-by-spec bead on a tree holding
// deploy/daemon/town-state.yaml earns when its description, ignoring case, lacks a word of removalSays.
func removalWarnings(s Spec) []string {
	if !s.HasLabel(revertwaiver.Label) || s.Target == nil {
		return nil
	}
	if _, ok := s.Target.Files["deploy/daemon/town-state.yaml"]; !ok {
		return nil
	}
	desc := strings.ToLower(s.Description)
	missing := slices.DeleteFunc(slices.Clone(removalSays), func(w string) bool { return strings.Contains(desc, w) })
	if len(missing) == 0 {
		return nil
	}
	return []string{fmt.Sprintf(removalWarnText, strings.Join(missing, ", "))}
}
