package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/steveyegge/gastown/internal/beadsql"
)

// eventsPageSizesReader returns the readPage seam for an events page's row
// sizes from table "event_sizes", refusing any failure that names db.
func (d *Daemon) eventsPageSizesReader(db, dataDir string, budget time.Duration, exportTable jsonlTableExporter) func(afterCreatedAt, afterID string, limit int) ([]int64, error) {
	return func(afterCreatedAt, afterID string, limit int) ([]int64, error) {
		if !validDBName.MatchString(db) {
			return nil, fmt.Errorf("events table page sizes: invalid database name %q", db)
		}
		repo, _ := JsonlBackupRepo(d.config.TownRoot, d.patrol())
		stage := filepath.Join(repo, db, eventsIncomingDir, "sizes")
		if err := os.MkdirAll(stage, 0755); err != nil {
			return nil, fmt.Errorf("%s: creating the events table page sizes stage: %w", db, err)
		}
		defer func() { _ = os.RemoveAll(stage) }()
		// One stage serves every statement: exportTableToJsonl writes through publishTableShards, which sets existing event_sizes shards aside, renames the new ones in, verifies their rows and removes the old ones, and a failed export returns an error before anything is read.
		read := func(q beadsql.Query) ([]string, error) {
			n, err := exportTable("event_sizes", q, stage, dataDir, budget)
			if err != nil || n == 0 {
				return nil, err
			}
			return readStagedEventSizes(stage)
		}
		after := func(createdAt string, limit int) ([]string, error) {
			return read(beadsql.BackupEventsAfterSizes(db, createdAt, limit))
		}
		group := func(createdAt, afterID string, limit int) ([]string, error) {
			return read(beadsql.BackupEventsGroupSizes(db, createdAt, afterID, limit))
		}
		lines, err := beadsql.WalkEventsAfter(after, group, afterCreatedAt, afterID, limit, func(line string) (string, string, error) {
			return eventsPageKeyset(json.RawMessage(line))
		})
		if err != nil {
			return nil, fmt.Errorf("%s: exporting the events table page sizes after %q: %w", db, afterID, err)
		}
		sizes, err := parseEventSizes(lines)
		if err != nil {
			return nil, fmt.Errorf("%s: reading the exported events table page sizes: %w", db, err)
		}
		return sizes, nil
	}
}

// readStagedEventSizes returns stage's event_sizes lines in file order.
func readStagedEventSizes(stage string) ([]string, error) {
	paths, err := jsonlShardPaths(stage, "event_sizes")
	if err == nil && len(paths) == 0 {
		err = errors.New("the staged event_sizes read is missing")
	}
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, path := range paths {
		got, err := readEventLines(path)
		if err != nil {
			return nil, err
		}
		lines = append(lines, got...)
	}
	return lines, nil
}

// parseEventSizes returns lines' value_bytes in order, refusing a row without one.
func parseEventSizes(lines []string) ([]int64, error) {
	var sizes []int64
	for _, line := range lines {
		var row map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &row); err != nil || row == nil {
			return nil, errors.New("the row has no value_bytes number: found a row that is not a JSON object")
		}
		raw, ok := row["value_bytes"]
		if !ok {
			return nil, errors.New("the row has no value_bytes number: value_bytes is missing")
		}
		// Dolt's client mode writes integers as JSON strings; an embedded read writes a number.
		switch c := raw[0]; {
		case c == '"':
			if s, err := strconv.Unquote(string(raw)); err == nil {
				if n, err := strconv.ParseInt(s, 10, 64); err == nil {
					sizes = append(sizes, n)
					continue
				}
			}
			return nil, errors.New("the row has no value_bytes number: found a string that is not an integer")
		case c == '-' || (c >= '0' && c <= '9'):
			if n, err := json.Number(raw).Int64(); err == nil {
				sizes = append(sizes, n)
				continue
			}
			return nil, errors.New("the row has no value_bytes number: found a number that is not an integer")
		default:
			return nil, fmt.Errorf("the row has no value_bytes number: found %s", map[byte]string{'t': "a boolean", 'f': "a boolean", 'n': "null", '{': "an object", '[': "an array"}[c])
		}
	}
	return sizes, nil
}

// planEventsChunks cuts non-negative row sizes into consecutive chunks whose
// rows sum to at most maxBytes, returning each chunk's row count in order. A
// row over maxBytes is a chunk of its own, so every row is covered once.
func planEventsChunks(sizes []int64, maxBytes int64) []int {
	var chunks []int
	for i := 0; i < len(sizes); {
		used, end := sizes[i], i+1
		for end < len(sizes) && sizes[end] <= maxBytes-used {
			used += sizes[end]
			end++
		}
		chunks = append(chunks, end-i)
		i = end
	}
	return chunks
}

// readEventsChunks reads one events page as the chunks planEventsChunks cut it,
// each chunk after the last row of the one before. A chunk that is empty, short
// or long, or whose last row is not an events row, is refused.
func readEventsChunks(chunks []int, afterCreatedAt, afterID string, readPage func(afterCreatedAt, afterID string, limit int) ([]json.RawMessage, error)) ([]json.RawMessage, error) {
	var rows []json.RawMessage
	for i, planned := range chunks {
		if planned < 1 {
			return nil, fmt.Errorf("events chunk %d of %d rows cannot be read", i, planned)
		}
		page, err := readPage(afterCreatedAt, afterID, planned)
		if err != nil {
			return nil, fmt.Errorf("reading events chunk %d after %q: %w", i, afterID, err)
		}
		if len(page) != planned {
			return nil, fmt.Errorf("events chunk %d planned %d rows, read %d", i, planned, len(page))
		}
		afterCreatedAt, afterID, err = eventsPageKeyset(page[len(page)-1])
		if err != nil {
			return nil, fmt.Errorf("events chunk %d: %w", i, err)
		}
		rows = append(rows, page...)
	}
	return rows, nil
}

// readEventsPageByBytes reads one events page after the keyset in chunks of at
// most maxBytes, planned from the row sizes readSizes returns once. A row over
// maxBytes is read alone and logged. A readSizes error is returned with no page
// read, never an unbounded fallback; no sizes is an empty page.
func readEventsPageByBytes(readSizes func() ([]int64, error), readPage func(afterCreatedAt, afterID string, limit int) ([]json.RawMessage, error), afterCreatedAt, afterID string, maxBytes int64, logf func(format string, args ...any)) ([]json.RawMessage, error) {
	if maxBytes < 1 {
		return nil, fmt.Errorf("events table: an events page of %d bytes cannot be read", maxBytes)
	}
	sizes, err := readSizes()
	if err != nil {
		return nil, fmt.Errorf("events table: reading the page sizes after %q: %w", afterID, err)
	}
	for i, size := range sizes {
		if size < 0 {
			return nil, fmt.Errorf("events table: row %d of the page has a size of %d bytes", i, size)
		}
		if size > maxBytes {
			logf("events table: a row of %d bytes is over the %d byte bound and is read alone", size, maxBytes)
		}
	}
	return readEventsChunks(planEventsChunks(sizes, maxBytes), afterCreatedAt, afterID, readPage)
}
