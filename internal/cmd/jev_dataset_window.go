package cmd

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
)

// jevDatasetWindow is how far back the hourly dataset refresh reads: the last
// 30 days, which keeps the hour's export small.
const jevDatasetWindow = 30 * 24 * time.Hour

// jevDatasetAllTimeEvery is the age at which the hourly refresh exports all
// time instead, so a dataset's full history is rebuilt once a week.
const jevDatasetAllTimeEvery = 7 * 24 * time.Hour

// jevDatasetFrom picks the window for the hour's dataset refresh from the time
// of the last all-time export: the zero time, meaning all time, while no
// all-time export has ever run (a zero lastAllTime is older than any week) or
// the last one is more than jevDatasetAllTimeEvery old; now minus
// jevDatasetWindow otherwise. A lastAllTime after now counts as fresh, so the
// hour reads the 30-day window rather than an all-time one.
func jevDatasetFrom(now, lastAllTime time.Time) time.Time {
	if now.Sub(lastAllTime) > jevDatasetAllTimeEvery {
		return time.Time{}
	}
	return now.Add(-jevDatasetWindow)
}

// jevAllTimeMarkerName is the file, under the dataset directory, that records
// the time of the last all-time export.
const jevAllTimeMarkerName = "all-time-at"

// readJevAllTimeMarker returns the time of the last all-time dataset export
// recorded in dir. A missing marker means no all-time export has ever run: the
// zero time and no error. A marker that cannot be read or parsed is the zero
// time and an error naming its path, so the hour treats it as never done.
func readJevAllTimeMarker(dir string) (time.Time, error) {
	path := filepath.Join(dir, jevAllTimeMarkerName)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("reading the all-time marker %s: %w", path, err)
	}
	// The marker is one RFC 3339 line, so the terminator is trimmed before the
	// parse rather than read as a corrupt time.
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(string(data)))
	if err != nil {
		return time.Time{}, fmt.Errorf("parsing the all-time marker %s: %w", path, err)
	}
	return t, nil
}

// writeJevAllTimeMarker records t as the time of the last all-time dataset
// export in dir: one UTC RFC 3339 line that readJevAllTimeMarker reads back. It
// creates dir when absent and replaces the marker atomically, so a reader sees
// the old time or the new one, never a partial line.
func writeJevAllTimeMarker(dir string, t time.Time) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating the dataset directory %s: %w", dir, err)
	}
	path := filepath.Join(dir, jevAllTimeMarkerName)
	// RFC3339Nano keeps any sub-second part, so the marker reads back as the
	// same instant that was written.
	line := t.UTC().Format(time.RFC3339Nano) + "\n"
	if err := atomicfile.WriteFile(path, []byte(line), 0o644); err != nil {
		return fmt.Errorf("writing the all-time marker %s: %w", path, err)
	}
	return nil
}
