package dashboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/steveyegge/gastown/internal/atomicfile"
)

// eventStoreLimit is how many alerts the events file keeps.
const eventStoreLimit = 100

// eventLine is one alert in the events file with the bytes it is written as.
type eventLine struct {
	alert Alert
	raw   []byte
}

// foldEventLines returns the events file data with add folded in. The lines of
// data that parse as an Alert and carry an id are kept as they are, and each
// alert in add is encoded as one line. Lines that share an id collapse to one:
// the one with the latest At wins, and on a tie the later one wins, so an added
// alert replaces a line with the same time. The result is ordered oldest first
// by At, keeps only the last eventStoreLimit lines and ends each line with a
// newline. An added alert with no id or a zero At is an error, and so is one
// that does not encode; each returns no data.
func foldEventLines(data []byte, add []Alert) ([]byte, error) {
	for _, a := range add {
		if a.ID == "" {
			return nil, errors.New("event store: an alert has no id")
		}
		if a.At.IsZero() {
			return nil, fmt.Errorf("event store: alert %s has no time", a.ID)
		}
	}
	var lines []eventLine
	for _, raw := range bytes.Split(data, []byte("\n")) {
		var a Alert
		if json.Unmarshal(raw, &a) != nil || a.ID == "" {
			continue
		}
		lines = append(lines, eventLine{alert: a, raw: raw})
	}
	for _, a := range add {
		raw, err := json.Marshal(a)
		if err != nil {
			return nil, fmt.Errorf("event store: encode alert %s: %w", a.ID, err)
		}
		lines = append(lines, eventLine{alert: a, raw: raw})
	}
	newest := make(map[string]int, len(lines))
	for i, l := range lines {
		j, seen := newest[l.alert.ID]
		if !seen || !l.alert.At.Before(lines[j].alert.At) {
			newest[l.alert.ID] = i
		}
	}
	var kept []eventLine
	for i, l := range lines {
		if newest[l.alert.ID] == i {
			kept = append(kept, l)
		}
	}
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].alert.At.Before(kept[j].alert.At) })
	if len(kept) > eventStoreLimit {
		kept = kept[len(kept)-eventStoreLimit:]
	}
	var out []byte
	for _, l := range kept {
		out = append(append(out, l.raw...), '\n')
	}
	return out, nil
}

// AppendEvents folds alerts into the events file at path through the shared
// atomic writer, and writes nothing when alerts is empty.
func AppendEvents(path string, alerts []Alert) error {
	if len(alerts) == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("event store: make directory: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("event store: read %s: %w", path, err)
	}
	merged, err := foldEventLines(data, alerts)
	if err != nil {
		return err
	}
	if err := atomicfile.WriteFile(path, merged, 0o644); err != nil {
		return fmt.Errorf("event store: write %s: %w", path, err)
	}
	return nil
}

// ReadEvents returns the alerts the events file at path keeps, in file order,
// at most the last eventStoreLimit. Lines that do not parse or carry no id are
// skipped; a missing file has no alerts and no error.
func ReadEvents(path string) ([]Alert, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("event store: read %s: %w", path, err)
	}
	var alerts []Alert
	for _, raw := range bytes.Split(data, []byte("\n")) {
		var a Alert
		if json.Unmarshal(raw, &a) != nil || a.ID == "" {
			continue
		}
		alerts = append(alerts, a)
	}
	if len(alerts) > eventStoreLimit {
		alerts = alerts[len(alerts)-eventStoreLimit:]
	}
	return alerts, nil
}
