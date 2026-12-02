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
// oldest reason, derived from the hold record on every tick. A hold whose
// oldest reason clears while a younger one remains derives the younger start
// instead, so it escalates once more; the recorded key suppresses the ticks
// after that (gt-mgaetw).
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
// key, so the next tick of the same oldest-reason start does not send it again.
func (d *Daemon) noteIdleUnderHoldEscalation(key string) {
	d.idleUnderHoldEscalatedMu.Lock()
	defer d.idleUnderHoldEscalatedMu.Unlock()
	if d.idleUnderHoldEscalated == nil {
		d.idleUnderHoldEscalated = map[string]bool{}
	}
	d.idleUnderHoldEscalated[key] = true
}

// resetIdleUnderHold forgets the sent keys once no hold is present, so a
// different hold that starts later is judged from scratch.
func (d *Daemon) resetIdleUnderHold() {
	d.idleUnderHoldEscalatedMu.Lock()
	defer d.idleUnderHoldEscalatedMu.Unlock()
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
// When the verdict is an escalation, the item is sent once under the key for
// the hold's oldest reason start (gt-mgaetw). The key is derived from the hold
// record on every tick, so a hold whose oldest reason clears while a younger
// one remains escalates once more, and the ticks after that send nothing. A
// send that fails is not recorded, so the next tick attempts it again, and the
// failing tick's item Summary says the escalation was not delivered.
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
		key := idleUnderHoldEscalationKey(rec)
		if !s.d.idleUnderHoldEscalationSent(key) {
			if err := s.d.escalateAlertCtx(ctx, key, idleUnderHoldSource, verdict.Summary); err != nil {
				// The key stays unrecorded so the next tick attempts the send
				// again rather than reading the silence as escalated, and this
				// tick's item says the send did not arrive.
				item.Summary += " escalation not delivered: " + err.Error()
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
