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

// outboxApplyFails holds one entry per ended seat whose outbox apply failed; its
// zero value is empty and reads the file on first use (gt-eduqxx, gt-a6yrpt).
type outboxApplyFails struct {
	mu     sync.Mutex
	seats  map[string]attention.OutboxApplyFailed
	loaded bool
}

// noteOutboxApplyFailed counts one more failed pass for the seat, keeping the
// newest cause (gt-eduqxx).
func (d *Daemon) noteOutboxApplyFailed(rig, seat, bead, cause string) {
	d.outboxApply.mu.Lock()
	defer d.outboxApply.mu.Unlock()
	d.loadOutboxApplyFailedLocked()
	if d.outboxApply.seats == nil {
		d.outboxApply.seats = map[string]attention.OutboxApplyFailed{}
	}
	n := d.outboxApply.seats[seat].Count + 1
	d.outboxApply.seats[seat] = attention.OutboxApplyFailed{Seat: seat, Rig: rig, Bead: bead, Cause: cause, Count: n}
	d.writeOutboxApplyFailedLocked()
}

// clearOutboxApplyFailed forgets the seat (gt-eduqxx). It writes only when the
// seat was recorded.
func (d *Daemon) clearOutboxApplyFailed(seat string) {
	d.outboxApply.mu.Lock()
	defer d.outboxApply.mu.Unlock()
	d.loadOutboxApplyFailedLocked()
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

// loadOutboxApplyFailedLocked reads the file once, on first use after the process
// starts. A missing file is empty; an unreadable or corrupt one is logged by name
// and read as empty, and the next write replaces it. The caller holds the mutex.
func (d *Daemon) loadOutboxApplyFailedLocked() {
	if d.outboxApply.loaded {
		return
	}
	d.outboxApply.loaded = true
	path := d.outboxApplyFailedPath()
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		d.logger.Printf("outbox-apply-failed store: cannot read %s, treating it as empty: %v", outboxApplyFailedFileName, err)
		return
	}
	var seats map[string]attention.OutboxApplyFailed
	if err := json.Unmarshal(data, &seats); err != nil {
		// The decode error can quote file content, so only the name is logged.
		d.logger.Printf("outbox-apply-failed store: %s is corrupt, treating it as empty", outboxApplyFailedFileName)
		return
	}
	d.outboxApply.seats = seats
}

// writeOutboxApplyFailedLocked persists the store after a change. A failed write is
// logged and memory stays authoritative. The caller holds the mutex.
func (d *Daemon) writeOutboxApplyFailedLocked() {
	path := d.outboxApplyFailedPath()
	if path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		d.logger.Printf("outbox-apply-failed store: cannot create its directory: %v", err)
		return
	}
	if err := atomicfile.WriteJSON(path, d.outboxApply.seats); err != nil {
		d.logger.Printf("outbox-apply-failed store: cannot write %s: %v", outboxApplyFailedFileName, err)
	}
}

// outboxApplyFailures is the snapshot the attention source reads, sorted by
// seat (gt-eduqxx).
func (d *Daemon) outboxApplyFailures() []attention.OutboxApplyFailed {
	d.outboxApply.mu.Lock()
	defer d.outboxApply.mu.Unlock()
	d.loadOutboxApplyFailedLocked()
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
