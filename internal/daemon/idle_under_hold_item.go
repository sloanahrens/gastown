package daemon

import (
	"fmt"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/dispatch"
)

// idleUnderHoldItem builds the item from the values one check read (gt-p2b56q). A
// failed read names itself and its error, never nil; otherwise an empty record is
// nil, and the item is built when judgeIdleUnderHold raises or names an unreadable reason.
func idleUnderHoldItem(rec dispatch.RedHoldRecord, holdErr error, now, lastLanding time.Time, landErr error, freeSeats bool, seatErr error) (*attention.Item, idleUnderHoldVerdict) {
	reads := []struct {
		what string
		err  error
	}{{"the red hold", holdErr}, {"the landings", landErr}, {"the seats", seatErr}}
	for _, r := range reads {
		if r.err != nil {
			return idleUnderHoldAttention(fmt.Sprintf("town idle check could not read %s: %v", r.what, r.err)), idleUnderHoldVerdict{}
		}
	}
	if len(rec.Reasons) == 0 {
		return nil, idleUnderHoldVerdict{}
	}
	v := judgeIdleUnderHold(rec, now, lastLanding, freeSeats)
	if !v.Raise && v.Summary == "" {
		return nil, v
	}
	return idleUnderHoldAttention(v.Summary), v
}

func idleUnderHoldAttention(summary string) *attention.Item {
	return &attention.Item{Key: "hold:idle", Kind: attention.KindIdleUnderHold, Severity: attention.SeverityHigh, Summary: summary}
}
