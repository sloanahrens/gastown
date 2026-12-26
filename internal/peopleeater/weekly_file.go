package peopleeater

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
)

// WeeklyRecord is the weekly report with the time the daemon fetched it.
type WeeklyRecord struct {
	At     time.Time `json:"at"`
	Weekly Weekly    `json:"weekly"`
}

// WeeklyPath is where the weekly report is recorded under townRoot.
func WeeklyPath(townRoot string) string {
	return filepath.Join(townRoot, ".runtime", "people-eater", "weekly.json")
}

// WriteWeekly records rec under townRoot atomically, mode 0600, creating the
// directory mode 0700 so it is no wider than the file.
func WriteWeekly(townRoot string, rec WeeklyRecord) error {
	path := WeeklyPath(townRoot)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("peopleeater: make weekly directory: %w", err)
	}
	if err := atomicfile.WriteJSONWithPerm(path, rec, 0o600); err != nil {
		return fmt.Errorf("peopleeater: write weekly: %w", err)
	}
	return nil
}

// RecordWeekly fetches the weekly report and records it under townRoot with At
// set to now. A fetch failure returns before writing, so an earlier file stays
// unchanged; a write failure returns WriteWeekly's error. A fetch error never
// holds the token.
func RecordWeekly(ctx context.Context, client *http.Client, baseURL, token, townRoot string, now time.Time) error {
	weekly, err := FetchWeekly(ctx, client, baseURL, token)
	if err != nil {
		return err
	}
	return WriteWeekly(townRoot, WeeklyRecord{At: now, Weekly: weekly})
}

// ReadWeekly reads the record WriteWeekly wrote; a missing file wraps fs.ErrNotExist.
func ReadWeekly(townRoot string) (WeeklyRecord, error) {
	data, err := os.ReadFile(WeeklyPath(townRoot))
	if err != nil {
		return WeeklyRecord{}, fmt.Errorf("peopleeater: read weekly: %w", err)
	}
	var rec WeeklyRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return WeeklyRecord{}, fmt.Errorf("peopleeater: parse weekly: %w", err)
	}
	return rec, nil
}
