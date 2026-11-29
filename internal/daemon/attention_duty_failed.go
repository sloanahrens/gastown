package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
)

// dutyFailedKeyPrefix is the key one parked duty's item carries; the overseer
// acks it to release the duty (gt-uk2n37).
const dutyFailedKeyPrefix = "duty-failed:"

// collectDutyFailed raises one high item per parked duty in the reconciler's
// record. An absent record raises nothing; any other read error fails the
// collection so the previous items stand (gt-uk2n37).
func (s *attentionSources) collectDutyFailed(context.Context) ([]attention.Item, error) {
	state, err := ReadDutyState(s.d.config.TownRoot)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		return nil, nil
	}
	var items []attention.Item
	for _, rec := range state.Duties {
		if rec.Parked != nil {
			items = append(items, attention.Item{
				Key: dutyFailedKeyPrefix + rec.Name, Kind: attention.KindDutyFailed,
				Severity: attention.SeverityHigh,
				Summary:  fmt.Sprintf("reconciler duty %s parked since %s: %s", rec.Name, rec.Parked.Since.Format(time.RFC3339), rec.Parked.Reason),
			})
		}
	}
	return items, nil
}
