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
// oldest reason. The start is recorded on the first escalation and kept, so a
// hold whose oldest reason clears while a younger one remains keeps the same
// key instead of escalating a second time (gt-mgaetw). resetIdleUnderHold
// clears it when no hold is present, so a hold that starts after an earlier
// one lifts escalates again.
func (d *Daemon) idleUnderHoldEscalationKey(rec dispatch.RedHoldRecord) string {
	oldest := time.Time{}
	for _, r := range rec.Reasons {
		if r.Since.IsZero() {
			continue
		}
		if oldest.IsZero() || r.Since.Before(oldest) {
			oldest = r.Since
		}
	}
	d.idleUnderHoldEscalatedMu.Lock()
	defer d.idleUnderHoldEscalatedMu.Unlock()
	if d.idleUnderHoldStart.IsZero() {
		d.idleUnderHoldStart = oldest
	}
	return "idle-under-hold:" + d.idleUnderHoldStart.UTC().Format(time.RFC3339)
}

// idleUnderHoldEscalationSent reports whether this daemon already sent the
// escalation for key.
func (d *Daemon) idleUnderHoldEscalationSent(key string) bool {
	d.idleUnderHoldEscalatedMu.Lock()
	defer d.idleUnderHoldEscalatedMu.Unlock()
	return d.idleUnderHoldEscalated[key]
}

// noteIdleUnderHoldEscalation records that this daemon sent the escalation for
// key, so the next tick of the same hold does not send it again.
func (d *Daemon) noteIdleUnderHoldEscalation(key string) {
	d.idleUnderHoldEscalatedMu.Lock()
	defer d.idleUnderHoldEscalatedMu.Unlock()
	d.idleUnderHoldEscalated = map[string]bool{key: true}
}

// resetIdleUnderHold forgets the hold this daemon last escalated once none is
// present, so a different hold that starts later is judged from scratch.
func (d *Daemon) resetIdleUnderHold() {
	d.idleUnderHoldEscalatedMu.Lock()
	defer d.idleUnderHoldEscalatedMu.Unlock()
	if d.idleUnderHoldStart.IsZero() && len(d.idleUnderHoldEscalated) == 0 {
		return
	}
	d.idleUnderHoldStart = time.Time{}
	d.idleUnderHoldEscalated = nil
}

// collectIdleUnderHold raises the idle-under-hold item (gt-0ew5aa). It reads the
// red hold first; a failed hold read goes to the item builder, which raises the
// item naming it. A hold with no reasons raises nothing and makes no further
// read, so a town that is not held stays silent and does not touch the landings
// or the ticks; it also forgets the hold it last escalated, so a later hold is
// judged from scratch. Only a hold with a reason is joined by the newest landing
// across the landing rigs and the free-seat state from the newest dispatcher
// tick, and a failed read of either raises the item naming it, never nothing.
//
// When the verdict is an escalation, the item is sent once as an escalation
// under the hold's key (gt-mgaetw). The key is the start of the hold's oldest
// reason when first escalated and does not move while the hold stands, so a
// reason clearing does not re-escalate the same hold. A send that fails is not
// recorded, so the next tick attempts it again.
func (s *attentionSources) collectIdleUnderHold(ctx context.Context) ([]attention.Item, error) {
	rec, holdErr := dispatch.ReadRedHold(s.d.config.TownRoot)
	if holdErr == nil && len(rec.Reasons) == 0 {
		s.d.resetIdleUnderHold()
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
		key := s.d.idleUnderHoldEscalationKey(rec)
		if !s.d.idleUnderHoldEscalationSent(key) {
			if err := s.d.escalateAlertCtx(ctx, key, idleUnderHoldSource, verdict.Summary); err != nil {
				// The helper logs the drop. This names the retry, and the key
				// stays unrecorded so the next tick attempts the send again
				// rather than reading the silence as escalated.
				if s.d.logger != nil {
					s.d.logger.Printf("idle_under_hold: escalation %s not delivered; retrying next tick", key)
				}
			} else {
				s.d.noteIdleUnderHoldEscalation(key)
			}
		}
	}
	return []attention.Item{*item}, nil
}
