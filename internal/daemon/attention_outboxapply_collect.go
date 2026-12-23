package daemon

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/steveyegge/gastown/internal/attention"
)

// outboxApplyFails holds one entry per ended seat whose outbox apply failed; its
// zero value is empty (gt-eduqxx).
type outboxApplyFails struct {
	mu    sync.Mutex
	seats map[string]attention.OutboxApplyFailed
}

// noteOutboxApplyFailed counts one more failed pass for the seat, keeping the
// newest cause (gt-eduqxx).
func (d *Daemon) noteOutboxApplyFailed(rig, seat, bead, cause string) {
	d.outboxApply.mu.Lock()
	defer d.outboxApply.mu.Unlock()
	if d.outboxApply.seats == nil {
		d.outboxApply.seats = map[string]attention.OutboxApplyFailed{}
	}
	n := d.outboxApply.seats[seat].Count + 1
	d.outboxApply.seats[seat] = attention.OutboxApplyFailed{Seat: seat, Rig: rig, Bead: bead, Cause: cause, Count: n}
}

// clearOutboxApplyFailed forgets the seat (gt-eduqxx).
func (d *Daemon) clearOutboxApplyFailed(seat string) {
	d.outboxApply.mu.Lock()
	defer d.outboxApply.mu.Unlock()
	delete(d.outboxApply.seats, seat)
}

// outboxApplyFailures is the snapshot the attention source reads, sorted by
// seat (gt-eduqxx).
func (d *Daemon) outboxApplyFailures() []attention.OutboxApplyFailed {
	d.outboxApply.mu.Lock()
	defer d.outboxApply.mu.Unlock()
	out := make([]attention.OutboxApplyFailed, 0, len(d.outboxApply.seats))
	for _, f := range d.outboxApply.seats {
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b attention.OutboxApplyFailed) int { return strings.Compare(a.Seat, b.Seat) })
	return out
}

// collectOutboxApplyFailed raises the high items for the failed seats; a nil
// source raises nothing (gt-eduqxx).
func (s *attentionSources) collectOutboxApplyFailed(context.Context) ([]attention.Item, error) {
	if s.outboxApplyFailed == nil {
		return nil, nil
	}
	return attention.OutboxApplyFailedItems(s.outboxApplyFailed()), nil
}
