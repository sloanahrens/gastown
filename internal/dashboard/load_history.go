package dashboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
)

// loadHistoryWindow is how far back a load history keeps its samples.
const loadHistoryWindow = 24 * time.Hour

// foldLoadHistory returns the load history data with one more sample. The
// result keeps, each with its newline, the lines of data that parse as a load
// sample and are not older than the window before at, drops the lines that do
// not parse, and ends with the sample at load. A zero at is an error, and so is
// an at or a load that does not encode; each returns no data.
func foldLoadHistory(data []byte, at time.Time, load float64) ([]byte, error) {
	if at.IsZero() {
		return nil, errors.New("load history: the sample has no time")
	}
	line, err := json.Marshal(LoadPoint{At: at, Load: load})
	if err != nil {
		return nil, fmt.Errorf("load history: encode the sample: %w", err)
	}
	cutoff := at.Add(-loadHistoryWindow)
	var out []byte
	for _, raw := range bytes.Split(data, []byte("\n")) {
		var p LoadPoint
		if json.Unmarshal(raw, &p) != nil || p.At.Before(cutoff) {
			continue
		}
		out = append(append(out, raw...), '\n')
	}
	return append(append(out, line...), '\n'), nil
}

// AppendLoadSample adds one load reading to the history file at path, the file
// the dashboard reads for its load trend. It makes the directory if it is
// missing, reads the file (a missing file is an empty history), folds the
// sample in and writes the result at mode 0644 through atomicfile, so a reader
// sees the old history or the new one. A directory that cannot be made, a file
// that exists and cannot be read, a fold that refuses the sample and a failed
// write are each returned, and none of them changes a file that exists.
func AppendLoadSample(path string, at time.Time, load float64) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return fmt.Errorf("load history: make the directory: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("load history: read %s: %w", filepath.Base(path), err)
	}
	out, err := foldLoadHistory(data, at, load)
	if err != nil {
		return err
	}
	if err := atomicfile.WriteFile(path, out, 0644); err != nil {
		return fmt.Errorf("load history: write %s: %w", filepath.Base(path), err)
	}
	return nil
}
