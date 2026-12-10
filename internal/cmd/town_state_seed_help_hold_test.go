package cmd

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/townstate"
)

// TestTownStateSeedHelpNamesTheRehearsalHold: the rehearsal paragraph says the
// claim gets the dispatch hold and nothing in the pod lifts it, and that the
// claim's daemon log is removed so the rehearsal daemon writes its own; the
// cut-over paragraph still names the hold. The help breaks its lines, so each
// paragraph is compared with its whitespace collapsed.
func TestTownStateSeedHelpNamesTheRehearsalHold(t *testing.T) {
	t.Parallel()
	unwrap := func(target string) string {
		return strings.Join(strings.Fields(paragraphNaming(t, townStateSeedCmd.Long, target)), " ")
	}
	rehearsal := unwrap("With --rehearsal")
	for _, want := range []string{
		dispatch.HoldFileName,
		"dispatch hold",
		"lifts it",
		"daemon log (" + townstate.DaemonLogRel + ") is removed first, so the rehearsal daemon writes its own",
	} {
		if !strings.Contains(rehearsal, want) {
			t.Errorf("the rehearsal paragraph does not say %q:\n%s", want, rehearsal)
		}
	}
	cutover := unwrap("Without --rehearsal (the live copy)")
	for _, want := range []string{dispatch.HoldFileName, "dispatch hold"} {
		if !strings.Contains(cutover, want) {
			t.Errorf("the cut-over paragraph does not say %q:\n%s", want, cutover)
		}
	}
}
