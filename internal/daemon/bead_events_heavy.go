package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
)

const (
	// beadEventsHeavyBytes is the bytes of events one bead may write in the
	// window before it raises an item; beadEventsHeavyWindow is the window summed.
	beadEventsHeavyBytes  = 5_000_000
	beadEventsHeavyWindow = 24 * time.Hour
	// eventsWeightStaleAfter is how old a record's counted_at may be before its
	// count is no longer trusted; eventsExportPatrol is the patrol that writes it.
	eventsWeightStaleAfter    = time.Hour
	eventsExportPatrol        = "jsonl_git_backup"
	eventsWeightUnreadableKey = "events-weight-unreadable"
)

// eventsWeightFullPassAllowance is how old counted_at may be while a full pass
// is moving, so a pass that restarts every cycle cannot stay silent.
const eventsWeightFullPassAllowance = 8 * time.Hour

// collectBeadEventsHeavy raises one item per bead whose events-weight buckets
// inside the last 24 hours sum to more than 5 MB, keyed <db>/<bead>. A record
// that cannot be read is skipped so it leaves the other databases' items raised
// (gt-ic48c4).
func (s *attentionSources) collectBeadEventsHeavy(context.Context) ([]attention.Item, error) {
	if s.d == nil || s.d.config == nil {
		return nil, nil
	}
	dir := filepath.Join(s.d.config.TownRoot, ".runtime", "events-weight")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", dir, err)
	}
	cutoff := s.now.Add(-beadEventsHeavyWindow)
	var items []attention.Item
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		db := strings.TrimSuffix(name, ".json")
		w, err := LoadEventsWeight(s.d.config.TownRoot, db)
		if err != nil {
			// collectEventsWeightUnreadable raises the record as its own item.
			continue
		}
		totals := map[string]int64{}
		for hour, beads := range w.Hours {
			if hour.Before(cutoff) || hour.After(s.now) {
				continue
			}
			for bead, n := range beads {
				totals[bead] += n
			}
		}
		for bead, n := range totals {
			if n > beadEventsHeavyBytes {
				items = append(items, attention.Item{
					Key:      db + "/" + bead,
					Kind:     attention.KindBeadEventsHeavy,
					Severity: attention.SeverityMedium,
					Summary:  fmt.Sprintf("%s/%s wrote %.1f MB of events in the last 24 hours: overwrite its notes with a short block and stop appending", db, bead, float64(n)/1_000_000),
				})
			}
		}
	}
	slices.SortFunc(items, func(a, b attention.Item) int { return strings.Compare(a.Key, b.Key) })
	return items, nil
}

// collectEventsWeightUnreadable raises one item keyed by database when its
// events-weight record cannot be read or its counted_at is over an hour old,
// one item keyed no-record when there is no record at all, and one item keyed
// directory when the record directory cannot be read; all only while the
// export patrol is on, so a stopped or failing count is never silent (gt-ic48c4).
// A stale record stays quiet while a full export pass is moving within
// eventsWeightFullPassAllowance and says when it stalls or overruns it (gt-jrj8x1).
func (s *attentionSources) collectEventsWeightUnreadable(context.Context) ([]attention.Item, error) {
	if s.d == nil || s.d.config == nil {
		return nil, nil
	}
	// A patrol that is switched off counts nothing, and a source built without
	// patrol wiring holds it off, so hand-built sources in tests raise nothing.
	if s.patrolOff == nil || s.patrolOff(eventsExportPatrol) {
		return nil, nil
	}
	dir := filepath.Join(s.d.config.TownRoot, ".runtime", "events-weight")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		entries = nil
	} else if err != nil {
		return []attention.Item{eventsWeightDirectoryItem(dir, err)}, nil
	}
	records := 0
	var items []attention.Item
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		records++
		db := strings.TrimSuffix(name, ".json")
		w, err := LoadEventsWeight(s.d.config.TownRoot, db)
		switch {
		case err != nil:
			items = append(items, eventsWeightUnreadableItem(db,
				fmt.Sprintf("its record %s could not be read: %v", filepath.Join(dir, name), err)))
		case s.now.Sub(w.CountedAt) > eventsWeightStaleAfter:
			why := fmt.Sprintf("its counted_at %s is over %s old", w.CountedAt.UTC().Format(time.RFC3339), eventsWeightStaleAfter)
			repo, _ := JsonlBackupRepo(s.d.config.TownRoot, s.d.patrol())
			if movedAt, ok := eventsWeightFullPassMovedAt(repo, db); ok {
				stalled := s.now.Sub(movedAt) > eventsWeightStaleAfter
				if !stalled && s.now.Sub(w.CountedAt) <= eventsWeightFullPassAllowance {
					continue
				}
				if stalled {
					why += fmt.Sprintf("; a full pass is in progress and its checkpoint has not moved since %s", movedAt.UTC().Format(time.RFC3339))
				} else {
					why += fmt.Sprintf("; a full pass is in progress and has not completed in %s", eventsWeightFullPassAllowance)
				}
			}
			items = append(items, eventsWeightUnreadableItem(db, why))
		}
	}
	if records == 0 {
		items = append(items, attention.Item{
			Key:      eventsWeightUnreadableKey + ":no-record",
			Kind:     attention.KindEventsWeightUnreadable,
			Severity: attention.SeverityMedium,
			Summary:  fmt.Sprintf("the events export patrol (%s) is on and no events-weight record exists, so the heavy-bead count has never run", eventsExportPatrol),
		})
	}
	return items, nil
}

// eventsWeightFullPassMovedAt reports whether db's full events export is in
// progress and when its checkpoint last changed; a completed, missing or
// unreadable state is not in progress (gt-jrj8x1).
func eventsWeightFullPassMovedAt(repo, db string) (time.Time, bool) {
	dir := filepath.Join(repo, db)
	st, err := readEventsExportState(dir)
	if err != nil || !st.FullExportedAt.IsZero() {
		return time.Time{}, false
	}
	info, err := os.Stat(eventsExportStatePath(dir))
	if err != nil {
		return time.Time{}, false
	}
	return info.ModTime(), true
}

// eventsWeightDirectoryItem is the item for a record directory that cannot be
// read, keyed events-weight-unreadable:directory (gt-ic48c4).
func eventsWeightDirectoryItem(dir string, err error) attention.Item {
	return attention.Item{
		Key:      eventsWeightUnreadableKey + ":directory",
		Kind:     attention.KindEventsWeightUnreadable,
		Severity: attention.SeverityMedium,
		Summary:  "events-weight records in " + dir + " could not be read: " + err.Error(),
	}
}

// eventsWeightUnreadableItem is one database's events-weight-unreadable item,
// keyed by the database so each database reconciles apart (gt-ic48c4).
func eventsWeightUnreadableItem(db, why string) attention.Item {
	return attention.Item{
		Key:      eventsWeightUnreadableKey + ":" + db,
		Kind:     attention.KindEventsWeightUnreadable,
		Severity: attention.SeverityMedium,
		Summary:  "events weight for database " + db + " cannot be trusted: " + why,
	}
}
