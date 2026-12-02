package daemon

import (
	"context"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/dispatch"
)

// collectIdleUnderHold raises the idle-under-hold item (gt-0ew5aa). It reads the
// red hold first; a failed hold read goes to the item builder, which raises the
// item naming it. A hold with no reasons raises nothing and makes no further
// read, so a town that is not held stays silent and does not touch the landings
// or the ticks. Only a hold with a reason is joined by the newest landing across
// the landing rigs and the free-seat state from the newest dispatcher tick, and
// a failed read of either raises the item naming it, never nothing.
func (s *attentionSources) collectIdleUnderHold(context.Context) ([]attention.Item, error) {
	rec, holdErr := dispatch.ReadRedHold(s.d.config.TownRoot)
	if holdErr == nil && len(rec.Reasons) == 0 {
		return nil, nil
	}
	var lastLanding time.Time
	var landErr error
	var freeSeats bool
	var seatErr error
	if holdErr == nil {
		lastLanding, landErr = idleUnderHoldLastLanding(s.d.config.TownRoot, s.landingRigs(), s.now)
		freeSeats, seatErr = idleUnderHoldFreeSeats(s.d.dispatchTickRecords())
	}
	item, _ := idleUnderHoldItem(rec, holdErr, s.now, lastLanding, landErr, freeSeats, seatErr)
	if item == nil {
		return nil, nil
	}
	return []attention.Item{*item}, nil
}
