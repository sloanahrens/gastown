package gocacheprog

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
)

// seenLine is one line of the first-seen file: a body id and when it was first seen.
type seenLine struct {
	ID   string    `json:"id"`
	Seen time.Time `json:"seen"`
}

// seenOK reports whether an id and time survive a write and read back; the reader drops any other pair.
func seenOK(id string, seen time.Time) bool { return validID([]byte(id)) && !seen.IsZero() }

// ReadFirstSeen returns the body id to first-seen time map at path. A missing file is an empty map,
// and a line that does not decode or is not seenOK is dropped.
func ReadFirstSeen(path string) (map[string]time.Time, error) {
	seen := map[string]time.Time{}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return seen, nil
	}
	if err != nil {
		return nil, fmt.Errorf("gocacheprog: first-seen %s: %w", path, err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		var l seenLine
		if json.Unmarshal([]byte(line), &l) == nil && seenOK(l.ID, l.Seen) {
			seen[l.ID] = l.Seen
		}
	}
	return seen, nil
}

// WriteFirstSeen writes seen to path as one JSON line per body, in id order, through atomicfile.
func WriteFirstSeen(path string, seen map[string]time.Time) error {
	var data []byte
	for _, id := range slices.Sorted(maps.Keys(seen)) {
		if !seenOK(id, seen[id]) {
			return fmt.Errorf("gocacheprog: first-seen %s: %q is not a hex id with a time", path, id)
		}
		line, err := json.Marshal(seenLine{ID: id, Seen: seen[id]})
		if err != nil {
			return fmt.Errorf("gocacheprog: first-seen %s: encode %s: %w", path, id, err)
		}
		data = append(append(data, line...), '\n')
	}
	if err := atomicfile.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("gocacheprog: first-seen %s: %w", path, err)
	}
	return nil
}
