package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
)

// seatOOMWindow is how far back the seat-oom rule reads: one day (gt-a6pwoe).
const seatOOMWindow = 24 * time.Hour

// seatOOMRow is the bead-peaks fields the rule reads; ended is ended_at parsed.
// A null oom_kills is an unknown count, so it stays nil and the row decides
// nothing (gt-a6pwoe).
type seatOOMRow struct {
	Rig           string `json:"rig"`
	Polecat       string `json:"polecat"`
	Bead          string `json:"bead"`
	EndedAt       string `json:"ended_at"`
	MemLimitBytes int64  `json:"mem_limit_bytes"`
	OOMKills      *int64 `json:"oom_kills"`
	ended         time.Time
}

// seatOOMCollector reads the sampler's rows; readFile and now are injected for tests.
type seatOOMCollector struct {
	townRoot string
	readFile func(string) ([]byte, error)
	now      func() time.Time
}

// collect raises one high item per seat whose newest row in the window counts
// an OOM kill; the newest row decides, so a later clean end clears the item. A
// row with an unknown count is ignored and decides nothing. A missing file is
// no items, a read error is returned so the previous items stay, and a line
// that does not parse is skipped because the sampler appends while this reads
// (gt-a6pwoe).
func (c seatOOMCollector) collect() ([]attention.Item, error) {
	path := filepath.Join(c.townRoot, ".runtime", "metrics", "resources", "bead-peaks.jsonl")
	data, err := c.readFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("seat oom: read %s: %w", path, err)
	}
	now, newest := c.now(), map[string]seatOOMRow{}
	for _, line := range bytes.Split(data, []byte("\n")) {
		var row seatOOMRow
		if json.Unmarshal(line, &row) != nil || row.Rig == "" || row.Polecat == "" || row.OOMKills == nil {
			continue
		}
		if row.ended, err = time.Parse(time.RFC3339, row.EndedAt); err != nil ||
			row.ended.Before(now.Add(-seatOOMWindow)) {
			continue
		}
		key := row.Rig + "/" + row.Polecat
		if have, ok := newest[key]; !ok || row.ended.After(have.ended) {
			newest[key] = row
		}
	}
	items := make([]attention.Item, 0, len(newest))
	for _, row := range newest {
		if *row.OOMKills > 0 {
			items = append(items, seatOOMItem(row))
		}
	}
	return items, nil
}

// collectSeatOOM runs the seat-oom collector over the town's own files.
func (s *attentionSources) collectSeatOOM(context.Context) ([]attention.Item, error) {
	return seatOOMCollector{s.d.config.TownRoot, os.ReadFile, func() time.Time { return s.now }}.collect()
}

// seatOOMItem is one seat's item naming its bead, kill count and memory limit.
func seatOOMItem(row seatOOMRow) attention.Item {
	bead, limit := row.Bead, "no limit"
	if bead == "" {
		bead = "no recorded bead"
	}
	if row.MemLimitBytes > 0 {
		limit = fmt.Sprintf("limit %d Mi", (row.MemLimitBytes+(1<<20)-1)/(1<<20))
	}
	return attention.Item{
		Key:      "seat-oom:" + row.Rig + "/" + row.Polecat,
		Kind:     attention.KindSeatOOM,
		Severity: attention.SeverityHigh,
		Rig:      row.Rig,
		Bead:     row.Bead,
		Summary:  fmt.Sprintf("%s/%s OOM kills: %d, %s, on %s", row.Rig, row.Polecat, *row.OOMKills, limit, bead),
	}
}

// seatOOMItemOwned reports whether an item belongs to this collector: a
// seat-oom item under the seat-oom key, kept when a read fails.
func seatOOMItemOwned(it attention.Item) bool {
	return it.Kind == attention.KindSeatOOM && strings.HasPrefix(it.Key, "seat-oom:")
}
