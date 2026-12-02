package daemon

import (
	"context"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/dispatch"
)

// collectIdleUnderHold raises the idle-under-hold item (gt-0ew5aa). It reads the
// red hold, the newest landing across the landing rigs, and the free-seat state
// from the newest dispatcher tick, then hands the three reads to the item builder.
// A failed read raises the item naming it, never nothing; a clean read raises
// the item only when the hold has stood past the raise bound.
func (s *attentionSources) collectIdleUnderHold(context.Context) ([]attention.Item, error) {
	rec, holdErr := dispatch.ReadRedHold(s.d.config.TownRoot)
	lastLanding, landErr := idleUnderHoldLastLanding(s.d.config.TownRoot, s.landingRigs(), s.now)
	freeSeats, seatErr := idleUnderHoldFreeSeats(s.d.dispatchTickRecords())
	item, _ := idleUnderHoldItem(rec, holdErr, s.now, lastLanding, landErr, freeSeats, seatErr)
	if item == nil {
		return nil, nil
	}
	return []attention.Item{*item}, nil
}
