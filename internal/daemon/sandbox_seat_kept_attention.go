package daemon

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/livework"
	"github.com/steveyegge/gastown/internal/supervisor"
)

// keptSeatAttentionAfter is how long a kept sandbox seat may stand before the
// queue wakes the overseer. The record's since is when the keep's reason began,
// so a keep that holds past this window is one the queue shows the overseer
// (gt-l38v7r).
const keptSeatAttentionAfter = 30 * time.Minute

// retiredRecordKeepReason is the keep reason a seat whose intent record does not
// say stop carries: the text sandbox_seat_end.go's keepReason returns for
// !Retired. A seat slung new work keeps this reason, because its record is the
// new run's and nothing has asked the new run to stop, so the reason alone is
// not a seat to wake anyone for (gt-jw437c). The seat end returns this constant
// rather than its own copy of the text, so the two cannot drift (gt-b87gmu).
const retiredRecordKeepReason = "the seat's record does not say stop: something still wants it"

// collectKeptSandboxSeats raises one high item per kept sandbox seat whose
// record's since is more than keptSeatAttentionAfter before now. The item names
// the seat, its bead and the age, and carries the daemon's own keep reason
// verbatim, so the overseer reads the reason the keep gave and never a guess at
// it. The key is the seat, so a seat raises one item however many ticks it stays
// kept, and the item clears when the record is gone.
//
// A seat that carries a reason a re-sling withholds on while its polecat hooks
// a different bead that is still live work (open, hooked or in progress) is not
// raised: that is a seat slung new work, not one waiting for the overseer
// (gt-jw437c, gt-b87gmu, gt-xqa3hs).
//
// A seat whose gateway count cannot be kept in its record (the tally's alarm) is
// raised at once, naming the alarm, whatever the record says: a record that
// cannot be read is then no collect failure, since the alarm already raised its
// seat (gt-7h38pd). A seat whose tally is the only trace of it (its record cannot
// be read or written) is raised the same way, unless the seat is nuked:
// a nuked seat is already gone, so the tally alone raises nothing for it
// (gt-5bch6b).
//
// An applied-outbox submission unread twice raises at once unless the seat is
// nuked or re-slung; a seat already raised keeps one item (gt-pencmq). The
// records are the only input. A record that cannot be read or decoded, or a
// store that cannot be listed, fails the collection rather than passing as an
// empty queue, so the previous tick's items are kept (collectAttention).
func (s *attentionSources) collectKeptSandboxSeats(_ context.Context) ([]attention.Item, error) {
	town := s.d.config.TownRoot
	seats, bad, err := KeptSandboxSeats(town)
	if err != nil {
		return nil, err
	}
	tallies := s.d.gatewayTallySnapshot()
	var unalarmed []string
	for _, path := range bad {
		if t, ok := tallies[badKeptSeatKey(town, path)]; ok && t.alarm != "" {
			continue
		}
		unalarmed = append(unalarmed, path)
	}
	if len(unalarmed) > 0 {
		return nil, fmt.Errorf("unreadable kept sandbox seat records: %s", strings.Join(unalarmed, ", "))
	}
	unread, err := unreadSeatSubmissions(town)
	if err != nil {
		return nil, fmt.Errorf("unread seat submissions: %w", err)
	}
	var out []attention.Item
	seen := make(map[string]bool, len(seats))
	for _, seat := range seats {
		key := gatewayTallyKey(seat.Rig, seat.Name)
		seen[key] = true
		tally := tallies[key]
		kept := s.now.Sub(seat.Since)
		// A seat whose gateway has stayed silent for the retry limit's ticks is
		// raised whatever its age (gt-7h38pd). The tally counts the same ticks
		// when the record cannot hold the count.
		if tally.alarm == "" && kept <= keptSeatAttentionAfter && max(seat.Tries, tally.tries) < gatewaySilentTickLimit {
			continue
		}
		reason := seat.Reason
		if tally.alarm != "" {
			reason = tally.alarm
		}
		// A seat slung new work since its record was written carries a reason
		// that says nothing about its own run — the retired-record one or the
		// sandbox-not-gone one. It is not a kept seat to wake anyone for
		// (gt-jw437c, gt-xqa3hs).
		if keptSeatReSlingWithholds(reason) {
			reSlung, err := s.keptSeatReSlung(seat)
			if err != nil {
				// A hook that cannot be read is never a re-sling: the seat
				// raises as it did before, and the log says why (gt-jw437c).
				s.d.logger.Printf("attention: kept sandbox seat %s/%s: %v", seat.Rig, seat.Name, err)
			} else if reSlung {
				continue
			}
		}
		out = append(out, keptSeatItem(seat.Rig, seat.Name, seat.Bead, parkedAge(kept), reason))
	}
	alarmOnly := make([]string, 0, len(tallies))
	for key, tally := range tallies {
		if !seen[key] && tally.alarm != "" {
			alarmOnly = append(alarmOnly, key)
		}
	}
	sort.Strings(alarmOnly)
	for _, key := range alarmOnly {
		rig, name, _ := strings.Cut(key, "/")
		if item, ok := s.alarmOnlyKeptSeatItem(rig, name, tallies[key].alarm); ok {
			out = append(out, item)
		}
	}
	raised := make(map[string]bool, len(out))
	for _, item := range out {
		raised[item.Key] = true
	}
	for _, u := range unread {
		if item, ok := s.unreadKeptSeatItem(u, raised); ok {
			raised[item.Key] = true
			out = append(out, item)
		}
	}
	return out, nil
}

// keptSeatReSlingWithholds reports whether reason is one a re-slung seat's
// kept-seat item is withheld for: the record-does-not-say-stop reason and the
// sandbox-not-confirmed-gone reason, each naming no fact about the seat's own
// run. Every other reason keeps the seat raising (gt-xqa3hs).
func keptSeatReSlingWithholds(reason string) bool {
	return reason == retiredRecordKeepReason || reason == sandboxNotGoneReason
}

// keptSeatReSlung reports whether the polecat now holds a bead other than the
// one the kept record names, and that bead is still live work — open, hooked or
// in progress: the shape of a seat slung new work after its record was written.
// The hook is read the way the patrol scan reads a polecat's hook
// (patrolScanHost.AgentRecord), from the seat's intent record alone, and the
// bead it names the way the scan reads a work bead.
//
// Every failed read is the error, never "no re-sling": a hook this cannot read
// leaves the seat raising as it did before, because a re-sling is the one
// answer that withholds an item (gt-jw437c).
func (s *attentionSources) keptSeatReSlung(seat KeptSandboxSeat) (bool, error) {
	h := &patrolScanHost{d: s.d}
	rec, err := h.AgentRecord(seat.Rig, seat.Name)
	if err != nil {
		return false, fmt.Errorf("cannot read its hook: %w", err)
	}
	hook := strings.TrimSpace(rec.HookBead)
	if hook == "" || hook == strings.TrimSpace(seat.Bead) {
		return false, nil
	}
	return beadIsLiveWork(h, seat.Rig, hook)
}

// keptSeatNuked reports whether the seat is nuked: its record reads turn_state
// nuked, or there is no record at all. `gt polecat nuke` removes the seat and
// its record (Manager.releaseSeat, clearIntentRecord), so the absence of a
// record is the trace the nuke leaves (gt-cg3w3q). The record is read through
// AgentRecord, which reads no agent bead (gt-a58nn4): a record that is present
// and silent, or in another state, is not nuked, and a failed read or check is
// the error, never "not nuked" (gt-btnzan), because nuked withholds an item.
func (s *attentionSources) keptSeatNuked(rig, name string) (bool, error) {
	h := &patrolScanHost{d: s.d}
	rec, err := h.AgentRecord(rig, name)
	if err != nil {
		return false, fmt.Errorf("cannot read its record: %w", err)
	}
	if rec.State == string(beads.AgentStateNuked) {
		return true, nil
	}
	present, err := intent.Exists(s.d.config.TownRoot, supervisor.IntentSeat(h.seat(rig, name)))
	if err != nil {
		return false, fmt.Errorf("cannot tell whether its record is gone: %w", err)
	}
	return !present, nil
}

// alarmOnlyKeptSeatItem builds the kept-seat item of a gateway tally with no
// readable record to raise, unless the seat is nuked: nuked is the trace of
// a seat already gone. A failed read withholds nothing: the item is raised all
// the same and the log names the seat and the error, because nuked is the one
// answer that withholds an item (gt-kgawkr).
func (s *attentionSources) alarmOnlyKeptSeatItem(rig, name, alarm string) (attention.Item, bool) {
	nuked, err := s.keptSeatNuked(rig, name)
	if err != nil {
		s.d.logger.Printf("attention: kept sandbox seat %s/%s: %v", rig, name, err)
	}
	if nuked {
		return attention.Item{}, false
	}
	return keptSeatItem(rig, name, "", "with no readable record", alarm), true
}

// unreadKeptSeatItem is the kept-seat item of a seat whose submission is unread
// twice, or false when the seat is nuked, re-slung, or already in raised. The
// outbox record is the item's whole source, because the failing patrol path
// writes no kept record (gt-pencmq); a failed check raises the item and logs.
func (s *attentionSources) unreadKeptSeatItem(u unreadSeatSubmission, raised map[string]bool) (attention.Item, bool) {
	seat := KeptSandboxSeat{Rig: u.Rig, Name: u.Polecat, Bead: u.Bead}
	nuked, err := s.keptSeatNuked(seat.Rig, seat.Name)
	if err != nil {
		s.d.logger.Printf("attention: kept sandbox seat %s/%s: %v", seat.Rig, seat.Name, err)
	}
	if nuked {
		return attention.Item{}, false
	}
	reSlung, err := s.keptSeatReSlung(seat)
	if err != nil {
		s.d.logger.Printf("attention: kept sandbox seat %s/%s: %v", seat.Rig, seat.Name, err)
	} else if reSlung {
		return attention.Item{}, false
	}
	item := keptSeatItem(seat.Rig, seat.Name, seat.Bead, "with an unread submission", u.Error)
	if raised[item.Key] {
		return attention.Item{}, false
	}
	return item, true
}

// beadIsLiveWork reports whether the rig's bead id is live work, by
// livework.Check over the way the patrol scan reads a work bead. The bead a seat
// was re-slung to is open or hooked, and the worker's first claim moves it on to
// in_progress. A bead no longer under way (closed, deferred, blocked) is not
// live, and its seat raises (gt-b87gmu).
func beadIsLiveWork(h *patrolScanHost, rig, id string) (bool, error) {
	return livework.Check(id, func(id string) (string, bool, error) {
		issue, err := h.readBeads(rig).Show(id)
		if err != nil || issue == nil {
			return "", false, err
		}
		return issue.Status, true, nil
	})
}

// keptSeatItem is the kept-seat item of one seat, carrying reason verbatim.
func keptSeatItem(rig, name, bead, age, reason string) attention.Item {
	shown := bead
	if shown == "" {
		shown = "no recorded bead"
	}
	return attention.Item{
		Key:      "sandbox-seat-kept:" + rig + "/" + name,
		Kind:     attention.KindSandboxSeatKept,
		Severity: attention.SeverityHigh,
		Rig:      rig,
		Bead:     bead,
		Summary:  fmt.Sprintf("%s/%s kept %s on %s: %s", rig, name, age, shown, reason),
	}
}

// keptSandboxSeatItem picks the kept-seat items out of the kind's previous
// items, so a failed collector keeps only its own (collectAttention).
func keptSandboxSeatItem(it attention.Item) bool {
	return it.Kind == attention.KindSandboxSeatKept && strings.HasPrefix(it.Key, "sandbox-seat-kept:")
}
