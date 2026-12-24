package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
)

// EventsWeight records the bytes of events rows each bead wrote per UTC hour in the last 24 hours (gt-35z9l8).
type EventsWeight struct {
	TownRoot  string                         `json:"-"`
	DB        string                         `json:"-"`
	CountedAt time.Time                      `json:"counted_at"`
	Hours     map[time.Time]map[string]int64 `json:"hours"`
}

// LoadEventsWeight reads db's record from townRoot; a missing file is a new record.
func LoadEventsWeight(townRoot, db string) (*EventsWeight, error) {
	data, err := os.ReadFile(filepath.Join(townRoot, ".runtime", "events-weight", db+".json"))
	if errors.Is(err, fs.ErrNotExist) {
		return &EventsWeight{TownRoot: townRoot, DB: db, Hours: map[time.Time]map[string]int64{}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: events weight: %w", db, err)
	}
	w := &EventsWeight{TownRoot: townRoot, DB: db}
	if err := json.Unmarshal(data, w); err != nil {
		return nil, fmt.Errorf("%s: events weight: %w", db, err)
	}
	if w.Hours == nil {
		return nil, fmt.Errorf("%s: events weight has no hours", db)
	}
	for hour, beads := range w.Hours {
		for bead, n := range beads {
			if bead == "" || n < 0 {
				return nil, fmt.Errorf("%s: events weight bucket %s: bead %q, %d bytes", db, hour, bead, n)
			}
		}
	}
	return w, nil
}

// Add sums each exported events JSON line's length under its issue_id in now's hour bucket, sets counted_at and drops buckets older than 24 hours; a bad line is an error naming the database and leaves the record as it was.
func (w *EventsWeight) Add(now time.Time, lines []string) error {
	add := map[string]int64{}
	for _, line := range lines {
		var row struct {
			IssueID string `json:"issue_id"`
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return fmt.Errorf("%s: events row: %w", w.DB, err)
		}
		if row.IssueID == "" {
			return fmt.Errorf("%s: events row has no issue_id", w.DB)
		}
		add[row.IssueID] += int64(len(line))
	}
	if w.Hours == nil {
		w.Hours = map[time.Time]map[string]int64{}
	}
	now = now.UTC()
	for hour := range w.Hours {
		if now.Sub(hour) > 24*time.Hour {
			delete(w.Hours, hour)
		}
	}
	if len(add) > 0 {
		hour := now.Truncate(time.Hour)
		if w.Hours[hour] == nil {
			w.Hours[hour] = map[string]int64{}
		}
		for bead, n := range add {
			w.Hours[hour][bead] += n
		}
	}
	w.CountedAt = now
	return nil
}

// Save atomically writes the record to <townRoot>/.runtime/events-weight/<db>.json.
func (w *EventsWeight) Save() error {
	return atomicfile.EnsureDirAndWriteJSON(filepath.Join(w.TownRoot, ".runtime", "events-weight", w.DB+".json"), w)
}
