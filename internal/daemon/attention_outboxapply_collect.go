package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/attention"
)

// outboxApplyFailedFileName is the store's file under the town daemon dir, so a
// recorded failure survives a daemon roll (gt-a6yrpt).
const outboxApplyFailedFileName = "outbox_apply_failed.json"

// outboxApplyStoreSeat keys the store's own item; a snapshot consumer skips it (gt-mz2duj).
const outboxApplyStoreSeat = "outbox-apply-failed-store"

// outboxApplyFails holds one entry per ended seat whose outbox apply failed; its
// zero value is empty and reads the file on first use (gt-eduqxx, gt-a6yrpt).
type outboxApplyFails struct {
	mu         sync.Mutex
	seats      map[string]attention.OutboxApplyFailed
	cleared    map[string]bool
	loaded     bool
	readFailed bool
	problem    string
}

// noteOutboxApplyFailed counts one more failed pass for the seat, keeping the
// newest cause (gt-eduqxx).
func (d *Daemon) noteOutboxApplyFailed(rig, seat, bead, cause string) {
	d.outboxApply.mu.Lock()
	defer d.outboxApply.mu.Unlock()
	d.loadOutboxApplyFailedLocked()
	// A failure noted after a clear made during an outage stands (gt-cqi7li).
	delete(d.outboxApply.cleared, seat)
	if d.outboxApply.seats == nil {
		d.outboxApply.seats = map[string]attention.OutboxApplyFailed{}
	}
	n := d.outboxApply.seats[seat].Count + 1
	d.outboxApply.seats[seat] = attention.OutboxApplyFailed{Seat: seat, Rig: rig, Bead: bead, Cause: cause, Count: n}
	d.writeOutboxApplyFailedLocked()
}

// clearOutboxApplyFailed forgets the seat (gt-eduqxx). It writes only when the
// seat was recorded. While the file cannot be read it remembers the clear for the
// merge and writes nothing (gt-cqi7li).
func (d *Daemon) clearOutboxApplyFailed(seat string) {
	d.outboxApply.mu.Lock()
	defer d.outboxApply.mu.Unlock()
	d.loadOutboxApplyFailedLocked()
	if d.outboxApply.readFailed {
		if d.outboxApply.cleared == nil {
			d.outboxApply.cleared = map[string]bool{}
		}
		d.outboxApply.cleared[seat] = true
		delete(d.outboxApply.seats, seat)
		return
	}
	if _, ok := d.outboxApply.seats[seat]; !ok {
		return
	}
	delete(d.outboxApply.seats, seat)
	d.writeOutboxApplyFailedLocked()
}

// outboxApplyFailedPath is the store's file, or "" when the daemon has no town
// root: the store then works in memory only (gt-a6yrpt).
func (d *Daemon) outboxApplyFailedPath() string {
	if d.config == nil || d.config.TownRoot == "" {
		return ""
	}
	return filepath.Join(d.config.TownRoot, "daemon", outboxApplyFailedFileName)
}

// loadOutboxApplyFailedLocked reads the file on first use after the process starts. A
// missing file is empty; a corrupt one reads as empty and sets problem; an unreadable
// one stays unloaded, so the next use retries, and sets readFailed. The caller holds
// the mutex.
func (d *Daemon) loadOutboxApplyFailedLocked() {
	if d.outboxApply.loaded {
		return
	}
	path := d.outboxApplyFailedPath()
	if path == "" {
		d.outboxApply.loaded = true
		return
	}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		// Logged on entry only; retries stay quiet until the file reads again (gt-cqi7li).
		if !d.outboxApply.readFailed {
			d.logger.Printf("outbox-apply-failed store: cannot read %s, holding writes: %v", outboxApplyFailedFileName, err)
		}
		d.outboxApply.readFailed = true
		d.outboxApply.problem = "the store file outbox_apply_failed.json cannot be read; recorded failures may be missing and writes are held"
		return
	}
	d.outboxApply.loaded = true
	if d.outboxApply.readFailed {
		d.logger.Printf("outbox-apply-failed store: %s is readable again", outboxApplyFailedFileName)
	}
	d.outboxApply.readFailed = false
	d.outboxApply.problem = ""
	cleared := d.outboxApply.cleared
	d.outboxApply.cleared = nil
	if err != nil {
		return
	}
	var seats map[string]attention.OutboxApplyFailed
	if err := json.Unmarshal(data, &seats); err != nil {
		// The decode error can quote file content, so only the name is logged.
		d.outboxApply.problem = "the store file outbox_apply_failed.json is corrupt and was read as empty; recorded failures may be missing"
		d.logger.Printf("outbox-apply-failed store: %s is corrupt, treating it as empty", outboxApplyFailedFileName)
		return
	}
	if seats == nil {
		seats = map[string]attention.OutboxApplyFailed{}
	}
	// A clear made while the read failed drops the file's entry for the seat (gt-cqi7li).
	for seat := range cleared {
		delete(seats, seat)
	}
	// Notes made while the read failed count on top of the file's passes.
	for seat, f := range d.outboxApply.seats {
		f.Count += seats[seat].Count
		seats[seat] = f
	}
	d.outboxApply.seats = seats
}

// writeOutboxApplyFailedLocked persists the store after a change. A failed write is
// logged and memory stays authoritative, and a write that lands clears the corrupt-file
// item (gt-c03uzu). A write is refused while the file cannot be read. The caller holds
// the mutex.
func (d *Daemon) writeOutboxApplyFailedLocked() {
	path := d.outboxApplyFailedPath()
	if path == "" {
		return
	}
	if d.outboxApply.readFailed {
		d.logger.Printf("outbox-apply-failed store: not writing: the file could not be read")
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		d.logger.Printf("outbox-apply-failed store: cannot create its directory: %v", err)
		return
	}
	if err := atomicfile.WriteJSON(path, d.outboxApply.seats); err != nil {
		d.logger.Printf("outbox-apply-failed store: cannot write %s: %v", outboxApplyFailedFileName, err)
	} else {
		d.outboxApply.problem = ""
	}
}

// outboxApplyFailures is the snapshot the attention source reads, sorted by seat
// (gt-eduqxx). While the store is unhealthy it adds one store item (gt-mz2duj).
func (d *Daemon) outboxApplyFailures() []attention.OutboxApplyFailed {
	d.outboxApply.mu.Lock()
	defer d.outboxApply.mu.Unlock()
	d.loadOutboxApplyFailedLocked()
	out := make([]attention.OutboxApplyFailed, 0, len(d.outboxApply.seats)+1)
	for _, f := range d.outboxApply.seats {
		out = append(out, f)
	}
	if d.outboxApply.problem != "" {
		out = append(out, attention.OutboxApplyFailed{Seat: outboxApplyStoreSeat, Bead: outboxApplyFailedFileName, Cause: d.outboxApply.problem, Count: 1})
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
