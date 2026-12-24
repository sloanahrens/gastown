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
)

// collectBeadEventsHeavy raises one item per bead whose events-weight buckets
// inside the last 24 hours sum to more than 5 MB, keyed <db>/<bead>. A record
// that cannot be read is an error naming its file, never skipped.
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
		path, db := filepath.Join(dir, name), strings.TrimSuffix(name, ".json")
		w, err := LoadEventsWeight(s.d.config.TownRoot, db)
		if err != nil {
			return nil, fmt.Errorf("events weight record %s: %w", path, err)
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
