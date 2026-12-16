package daemon

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
)

// heartbeatStepPanicWindow is how long a recovered heartbeat step panic keeps
// its attention item (gt-2gtjpn).
const heartbeatStepPanicWindow = time.Hour

// heartbeatPanicRecord is one recovered panic of a heartbeat step: the step's
// name, the scrubbed and cut panic value, and when it was recovered.
type heartbeatPanicRecord struct {
	step, value string
	at          time.Time
}

// heartbeatPanicRecords holds the newest recovered panic per heartbeat step.
// The zero value is ready to use.
type heartbeatPanicRecords struct {
	mu     sync.Mutex
	byStep map[string]heartbeatPanicRecord
}

// note replaces the step's record with rec, so one step keeps one record.
func (p *heartbeatPanicRecords) note(rec heartbeatPanicRecord) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.byStep == nil {
		p.byStep = make(map[string]heartbeatPanicRecord)
	}
	p.byStep[rec.step] = rec
}

// since returns the records recovered at or after cutoff, sorted by step.
func (p *heartbeatPanicRecords) since(cutoff time.Time) []heartbeatPanicRecord {
	p.mu.Lock()
	defer p.mu.Unlock()
	var recs []heartbeatPanicRecord
	for _, rec := range p.byStep {
		if !rec.at.Before(cutoff) {
			recs = append(recs, rec)
		}
	}
	slices.SortFunc(recs, func(a, b heartbeatPanicRecord) int { return cmp.Compare(a.step, b.step) })
	return recs
}

// noteHeartbeatStepPanic logs a panic recovered from one heartbeat step and
// records it for the heartbeat-step-panic attention item. The value is scrubbed
// and cut like a tier sweep cause, so it stays one line.
func (d *Daemon) noteHeartbeatStepPanic(name string, r any) {
	value := tierSweepScrubCause(fmt.Sprint(r))
	d.logger.Printf("Heartbeat step %q panicked; the step failed for this tick: %s", name, value)
	d.heartbeatPanics.note(heartbeatPanicRecord{step: name, value: value, at: d.clk().Now()})
}

// collectHeartbeatStepPanic raises one heartbeat-step-panic item per step whose
// newest recovered panic is no older than heartbeatStepPanicWindow at s.now,
// sorted by step (gt-2gtjpn).
func (s *attentionSources) collectHeartbeatStepPanic(context.Context) ([]attention.Item, error) {
	if s.d == nil {
		return nil, nil
	}
	var items []attention.Item
	for _, rec := range s.d.heartbeatPanics.since(s.now.Add(-heartbeatStepPanicWindow)) {
		items = append(items, attention.HeartbeatStepPanicItem(rec.step, rec.value))
	}
	return items, nil
}
