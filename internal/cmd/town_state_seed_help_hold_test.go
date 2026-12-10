package cmd

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/dispatch"
)

// TestTownStateSeedHelpNamesTheRehearsalHold: the seed's long help says the
// rehearsal claim also gets the empty dispatch hold, so its dispatcher starts
// held and nothing in the pod lifts it; the cut-over paragraph still names it.
func TestTownStateSeedHelpNamesTheRehearsalHold(t *testing.T) {
	t.Parallel()
	hold := "dispatch hold file (" + dispatch.HoldFileName + ")"
	rehearsal := paragraphNaming(t, townStateSeedCmd.Long, "With --rehearsal")
	for _, want := range []string{hold, "starts held", "nothing in the pod lifts it"} {
		if !strings.Contains(rehearsal, want) {
			t.Errorf("the rehearsal paragraph does not say %q:\n%s", want, rehearsal)
		}
	}
	cutover := paragraphNaming(t, townStateSeedCmd.Long, "Without --rehearsal (the live copy)")
	if !strings.Contains(cutover, hold) {
		t.Errorf("the cut-over paragraph does not say %q:\n%s", hold, cutover)
	}
}
