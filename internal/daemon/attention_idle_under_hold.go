package daemon

import (
	"context"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/dispatch"
)

// idleUnderHoldSource is the escalation source the idle-under-hold item is
// sent under.
const idleUnderHoldSource = "idle_under_hold"

// idleUnderHoldEscalationKey names one hold's escalation by the start of its
// oldest reason, so the same hold keeps one key across ticks and a hold that
// starts later is a new key (gt-mgaetw).
func idleUnderHoldEscalationKey(rec dispatch.RedHoldRecord) string {
	oldest := time.Time{}
	for _, r := range rec.Reasons {
		if r.Since.IsZero() {
			continue
		}
		if oldest.IsZero() || r.Since.Before(oldest) {
			oldest = r.Since
		}
	}
	return "idle-under-hold:" + oldest.UTC().Format(time.RFC3339)
}

// idleUnderHoldEscalationSent reports whether this daemon already sent the
// escalation for key.
func (d *Daemon) idleUnderHoldEscalationSent(key string) bool {
	d.idleUnderHoldEscalatedMu.Lock()
	defer d.idleUnderHoldEscalatedMu.Unlock()
	return d.idleUnderHoldEscalated[key]
}

// noteIdleUnderHoldEscalation records that this daemon sent the escalation for
// key, so the next tick does not send it again. The hold record names one hold
// at a time, so its key replaces any earlier one and the map stays one entry.
func (d *Daemon) noteIdleUnderHoldEscalation(key string) {
	d.idleUnderHoldEscalatedMu.Lock()
	defer d.idleUnderHoldEscalatedMu.Unlock()
	d.idleUnderHoldEscalated = map[string]bool{key: true}
}

// collectIdleUnderHold raises the idle-under-hold item (gt-0ew5aa). It reads the
// red hold first; a failed hold read goes to the item builder, which raises the
// item naming it. A hold with no reasons raises nothing and makes no further
// read, so a town that is not held stays silent and does not touch the landings
// or the ticks. Only a hold with a reason is joined by the newest landing across
// the landing rigs and the free-seat state from the newest dispatcher tick, and
// a failed read of either raises the item naming it, never nothing.
//
// When the verdict is an escalation, the item is sent once as an escalation
// under the hold's key (gt-mgaetw). A send that fails is not recorded, so the
// next tick attempts it again.
func (s *attentionSources) collectIdleUnderHold(ctx context.Context) ([]attention.Item, error) {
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
	item, verdict := idleUnderHoldItem(rec, holdErr, s.now, lastLanding, landErr, freeSeats, seatErr)
	if item == nil {
		return nil, nil
	}
	if verdict.Escalate {
		key := idleUnderHoldEscalationKey(rec)
		if !s.d.idleUnderHoldEscalationSent(key) {
			if err := s.d.escalateAlertCtx(ctx, key, idleUnderHoldSource, verdict.Summary); err == nil {
				s.d.noteIdleUnderHoldEscalation(key)
			}
		}
	}
	return []attention.Item{*item}, nil
}
