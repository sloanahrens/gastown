package peopleeater

import (
	"encoding/json"
	"fmt"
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

// WriteWeekly records rec under townRoot atomically, mode 0600, creating the directory.
func WriteWeekly(townRoot string, rec WeeklyRecord) error {
	if err := atomicfile.EnsureDirAndWriteJSONWithPerm(WeeklyPath(townRoot), rec, 0o600); err != nil {
		return fmt.Errorf("peopleeater: write weekly: %w", err)
	}
	return nil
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
