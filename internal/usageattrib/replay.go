package usageattrib

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
)

// ReplayStore is the usage_records store a replay reads existing rows from, checks new ones against and writes them to.
type ReplayStore interface {
	ReadUsageRecords(ctx context.Context, since time.Time, limit int) ([]beads.UsageRecordRow, error)
	// CheckUsageRecordRow refuses what WriteUsageRecord refuses before it
	// writes, and writes nothing: a dry run counts a row it accepts as written.
	CheckUsageRecordRow(ctx context.Context, row beads.UsageRecordRow) error
	WriteUsageRecord(ctx context.Context, row beads.UsageRecordRow) error
}

// replayRowsLimit caps the one read of the existing rows. A zero limit is bd's
// own default, not every row, so the read names a cap; a read that fills it may
// have left rows behind, and a duplicate check that cannot see every row would
// write a record twice, so the pass refuses instead. The dashboard's rows read
// names the same cap.
const replayRowsLimit = 20000

// ReplayResult counts one pass; on a dry run Written is the rows an apply would write.
type ReplayResult struct {
	Files, Written int
	// The files the pass left alone, each under its own reason: Existing has a
	// row, OldFormat is the retired script writer's, NoSampleTime has no end.
	Existing, OldFormat, NoSampleTime int
	Failed                            []error // the record files not written, with their first error
}

// Skipped is the files the pass left alone, whatever the reason.
func (r ReplayResult) Skipped() int { return r.Existing + r.OldFormat + r.NoSampleTime }

// Replay writes a usage_records row for each record file under usageDir whose bead and kind has none, and none for the rest: bd sample add has no retry, so a second row would store the record twice.
// The existing rows are read once from store, the store the new rows go to, so the check never sees another store's rows.
// A file that cannot be read or filed is counted failed and the pass goes on; a rows read that fails, or that fills its cap, returns before any write.
// A file whose "sessions" holds objects, the shape the retired script writer left, and a record with no end are skipped under their own reason rather than failed: neither is an input this pass files.
// dryRun puts each row through store's own precheck and writes nothing, so its counts are an apply's.
func Replay(ctx context.Context, usageDir string, store ReplayStore, dryRun bool) (ReplayResult, error) {
	paths, err := RecordFilePaths(usageDir)
	if err != nil {
		return ReplayResult{}, err
	}
	res := ReplayResult{Files: len(paths)}
	rows, err := store.ReadUsageRecords(ctx, time.Time{}, replayRowsLimit)
	if err != nil {
		return res, fmt.Errorf("usageattrib: reading the usage rows: %w", err)
	}
	if len(rows) >= replayRowsLimit {
		return res, fmt.Errorf("usageattrib: the usage rows read filled its cap of %d, so the existing rows cannot be taken whole; refusing to write", replayRowsLimit)
	}
	existing := make(map[[2]string]bool, len(rows))
	for _, row := range rows {
		existing[[2]string{row.Record.Bead, row.Record.Kind}] = true
	}
	for _, path := range paths {
		st, oldFormat, err := readReplayFile(path)
		if err != nil {
			res.Failed = append(res.Failed, fmt.Errorf("%s: %w", path, err))
			continue
		}
		if oldFormat {
			res.OldFormat++
			continue
		}
		if existing[[2]string{st.Record.Bead, st.Record.Kind}] {
			res.Existing++
			continue
		}
		if st.Record.End.IsZero() {
			res.NoSampleTime++
			continue
		}
		row := beads.UsageRecordRow{BuiltAt: st.Record.End, Record: st.Record, Sessions: st.Sessions}
		err = checkRecord(st.Record)
		switch {
		case err == nil && dryRun:
			err = store.CheckUsageRecordRow(ctx, row)
		case err == nil:
			err = store.WriteUsageRecord(ctx, row)
		}
		if err != nil {
			res.Failed = append(res.Failed, fmt.Errorf("%s: %w", path, err))
			continue
		}
		res.Written++
	}
	return res, nil
}

// readReplayFile reads one record file for a replay. A file whose "sessions"
// holds objects, the retired script writer's shape, is reported as old format
// and not decoded: its sessions cannot be told apart as ids.
func readReplayFile(path string) (Stored, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Stored{}, false, fmt.Errorf("usageattrib: reading %s: %w", path, err)
	}
	var probe struct {
		Sessions []json.RawMessage `json:"sessions"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return Stored{}, false, fmt.Errorf("usageattrib: %s is not a record this package wrote: %w", path, err)
	}
	for _, raw := range probe.Sessions {
		if raw = bytes.TrimSpace(raw); len(raw) > 0 && raw[0] == '{' {
			return Stored{}, true, nil
		}
	}
	var s storedRecord
	if err := json.Unmarshal(data, &s); err != nil {
		return Stored{}, false, fmt.Errorf("usageattrib: %s is not a record this package wrote: %w", path, err)
	}
	// "null" and "{}" parse into an empty record; a file naming no bead is not
	// one this package wrote, and must not pass as a record with no end.
	if s.Bead == "" {
		return Stored{}, false, fmt.Errorf("usageattrib: %s is not a record this package wrote: it names no bead", path)
	}
	return storedOf(s), false, nil
}
