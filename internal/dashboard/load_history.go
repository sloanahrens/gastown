package dashboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"time"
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
