package metrics

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"
)

// The bdgw group: how near the bd gateway came to its slot cap in the last hour,
// and how many calls it refused. The daemon appends a row per closed window to
// <town>/.runtime/metrics/bdgw/<UTC date>.jsonl. refused counts from the
// gateway's start, so a fall in window_seq or refused is a restart and the new
// value counts from zero.
//
//	bdgw_slot_peak_1h   the largest window_peak of the hour's rows
//	bdgw_slot_capacity  the newest row's capacity
//	bdgw_refused_1h     the rises in refused over the hour, from the last row before it
type bdgwSource struct{}

func (bdgwSource) Group() string { return "bdgw" }

// Collect leaves the group null with an error when no file exists for today or
// yesterday, when the hour holds no row, or when a file cannot be read or holds
// a bad row. The last segment with no newline is still being written: not read.
func (bdgwSource) Collect(_ context.Context, env Env) (map[string]any, error) {
	now := env.now().UTC()
	dir := filepath.Join(env.Town, ".runtime", "metrics", "bdgw")
	roll := &bdgwRollup{from: now.Add(-time.Hour), to: now}
	found := false
	for _, day := range []time.Time{now.AddDate(0, 0, -1), now} {
		path := filepath.Join(dir, day.Format("2006-01-02")+".jsonl")
		data, err := env.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil {
			found = true
			err = roll.addFile(data)
		}
		if err != nil {
			return nil, fmt.Errorf("bdgw file %s: %w", path, err)
		}
	}
	if !found || roll.rows == 0 {
		return nil, fmt.Errorf("no bdgw row in the hour before %s under %s", now.Format(time.RFC3339), dir)
	}
	return map[string]any{
		"bdgw_slot_peak_1h":  roll.peak,
		"bdgw_slot_capacity": roll.capacity,
		"bdgw_refused_1h":    roll.refused,
	}, nil
}

// bdgwRow is one line the daemon writes; a nil pointer is a field the row lacks.
type bdgwRow struct {
	TS         string  `json:"ts"`
	WindowSeq  *uint64 `json:"window_seq"`
	WindowPeak *uint64 `json:"window_peak"`
	Capacity   *uint64 `json:"capacity"`
	Refused    *uint64 `json:"refused"`
}

// bdgwRollup folds the rows, oldest first, into the hour's columns. The last
// row before the hour is the baseline for the rises, so a rise from a row
// before the hour is counted and a restart's whole new count is counted.
type bdgwRollup struct {
	from, to                time.Time
	rows                    int
	peak, capacity, refused uint64
	seen                    bool
	lastSeq, lastRefused    uint64
}

// addFile folds one file's rows in, dropping the segment after its last newline.
func (r *bdgwRollup) addFile(data []byte) error {
	lines := bytes.Split(data, []byte("\n"))
	for i, line := range lines[:len(lines)-1] {
		if err := r.addRow(line); err != nil {
			return fmt.Errorf("row %d: %w", i+1, err)
		}
	}
	return nil
}

func (r *bdgwRollup) addRow(line []byte) error {
	var row bdgwRow
	if err := json.Unmarshal(line, &row); err != nil {
		return err
	}
	at, err := time.Parse(time.RFC3339, row.TS)
	if err != nil {
		return err
	}
	if row.WindowSeq == nil || row.WindowPeak == nil || row.Capacity == nil || row.Refused == nil {
		return errors.New("window_seq, window_peak, capacity or refused missing")
	}
	if at.After(r.to) {
		return nil
	}
	var rise uint64
	switch {
	case !r.seen: // no row before this one: it is the baseline
	case *row.WindowSeq < r.lastSeq || *row.Refused < r.lastRefused:
		rise = *row.Refused // a restart: all of the new count is new
	default:
		rise = *row.Refused - r.lastRefused
	}
	r.seen, r.lastSeq, r.lastRefused = true, *row.WindowSeq, *row.Refused
	if at.Before(r.from) {
		return nil // only the baseline
	}
	r.refused += rise
	r.peak = max(r.peak, *row.WindowPeak)
	r.capacity = *row.Capacity
	r.rows++
	return nil
}
