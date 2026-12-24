package attention

import (
	"fmt"
	"slices"
	"strings"
)

// BirdRejectionItem returns the low item a crew bird raises when its om review
// rejections are over 15% of its verdicts in the last seven days (gt-r38lj7).
// rejected holds one bead id per rejection, newest first; fewer than three
// rejections never raise it.
func BirdRejectionItem(name string, approvals int, rejected []string) (Item, bool) {
	rejections, verdicts := len(rejected), approvals+len(rejected)
	if rejections < 3 || rejections*100 <= 15*verdicts {
		return Item{}, false
	}
	var beads []string
	for _, id := range rejected {
		if len(beads) < 3 && !slices.Contains(beads, id) {
			beads = append(beads, id)
		}
	}
	return Item{
		Key:      "bird-rejections:" + name,
		Kind:     KindBirdRejections,
		Severity: SeverityLow,
		Summary: fmt.Sprintf("bird %s: %d of %d om review verdicts rejected in the last 7 days, over the 15%% line; rejected beads, newest first: %s",
			name, rejections, verdicts, strings.Join(beads, ", ")),
	}, true
}
