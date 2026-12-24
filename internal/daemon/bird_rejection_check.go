package daemon

import (
	"strings"

	"github.com/steveyegge/gastown/internal/attention"
)

// birdRejectionsUnrunnable keeps the standing bird items, acks included, and adds
// a low check item naming the error, so a check that cannot run never reads clean.
func birdRejectionsUnrunnable(prev attention.State, err error) []attention.Item {
	out := make([]attention.Item, 0, len(prev.Items)+1)
	for _, it := range prev.Items {
		if it.Kind == attention.KindBirdRejections && strings.HasPrefix(it.Key, "bird-rejections:") {
			out = append(out, it)
		}
	}
	return append(out, attention.Item{
		Key:      "bird-rejections-check",
		Kind:     attention.KindBirdRejections,
		Severity: attention.SeverityLow,
		Summary:  "the bird rejection check cannot run: " + err.Error(),
	})
}
