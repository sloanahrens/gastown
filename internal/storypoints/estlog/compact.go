package estlog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// preCompactStamp is the UTC time that ends a pre-compact file's name.
const preCompactStamp = "20060102T150405"

// DroppedRecord names a record Compact removed.
type DroppedRecord struct {
	BeadID          string
	DescriptionHash string
}

// CompactResult reports what a Compact run did: the bytes and lines of the log
// before and after, and each record it dropped.
type CompactResult struct {
	BytesBefore, BytesAfter int
	LinesBefore, LinesAfter int
	Dropped                 []DroppedRecord
	// HeapPeak is the larger heap in use around the read-back check; zero when nothing was rewritten.
	HeapPeak uint64
}

// Compact rewrites the log of townRoot without records that a later line names
// and whose time is before cutoff; every other line stays as it was, in order.
// The old log is kept as estimates.jsonl.pre-compact-<now, UTC>, and once the
// rewrite lands, pre-compact files more than 14 days before now are removed.
func Compact(townRoot string, cutoff, now time.Time) (CompactResult, error) {
	return compactLog(osLogFS{}, townRoot, cutoff, now)
}

// compactFS is the filesystem a compaction writes through beyond the append's.
type compactFS interface {
	logFS
	WriteFile(path string, data []byte) error
	Rename(oldname, newname string) error
}

func (osLogFS) WriteFile(path string, data []byte) error { return os.WriteFile(path, data, 0o644) }

func (osLogFS) Rename(oldname, newname string) error { return os.Rename(oldname, newname) }

func compactLog(fsys compactFS, townRoot string, cutoff, now time.Time) (CompactResult, error) {
	path := Path(townRoot)
	if path == "" {
		return CompactResult{}, ErrNoTownRoot
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return CompactResult{}, nil
	}
	unlock, err := fsys.Lock(path + ".lock")
	if err != nil {
		return CompactResult{}, fmt.Errorf("storypoints/estlog: locking %s: %w", path, err)
	}
	defer unlock()
	raw, err := os.ReadFile(path) //nolint:gosec // G304: the path is under the town root
	if err != nil {
		return CompactResult{}, fmt.Errorf("storypoints/estlog: reading %s: %w", path, err)
	}
	lines := bytes.SplitAfter(raw, []byte("\n"))
	last := lastIndex(lines)
	var kept bytes.Buffer
	var dropped []DroppedRecord
	for i, line := range lines {
		if r := recordOf(line); r != nil && last[r.BeadID] > i && r.Time.Before(cutoff) {
			dropped = append(dropped, DroppedRecord{BeadID: r.BeadID, DescriptionHash: r.DescriptionHash})
			continue
		}
		kept.Write(line)
	}
	// With nothing dropped kept is the log again, so its counts are the log's.
	res := CompactResult{BytesBefore: len(raw), BytesAfter: kept.Len(), LinesBefore: countLines(raw), LinesAfter: countLines(kept.Bytes()), Dropped: dropped}
	if len(dropped) == 0 {
		return res, nil
	}
	dir := filepath.Dir(path)
	tmp := filepath.Join(dir, ".estimates.jsonl.tmp")
	// fail removes the temp file, which leaves the log as it was, and returns err.
	fail := func(err error) (CompactResult, error) {
		if rmErr := os.Remove(tmp); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			err = errors.Join(err, rmErr)
		}
		return CompactResult{}, err
	}
	if err := fsys.WriteFile(tmp, kept.Bytes()); err != nil {
		return fail(fmt.Errorf("storypoints/estlog: writing the temp file for %s: %w", path, err))
	}
	heapBefore := heapInUse()
	back, err := os.ReadFile(tmp) //nolint:gosec // G304: the temp file is under the town root
	if err != nil {
		return fail(fmt.Errorf("storypoints/estlog: reading back the temp file for %s: %w", path, err))
	}
	if !bytes.Equal(back, kept.Bytes()) {
		return fail(fmt.Errorf("storypoints/estlog: the temp file for %s reads back other bytes than it wrote", path))
	}
	if err := keepsLastRecords(raw, back); err != nil {
		return fail(fmt.Errorf("storypoints/estlog: refusing the rewrite of %s: %w", path, err))
	}
	res.HeapPeak = max(heapBefore, heapInUse())
	pre := path + ".pre-compact-" + now.UTC().Format(preCompactStamp)
	if err := os.Link(path, pre); err != nil {
		return fail(fmt.Errorf("storypoints/estlog: keeping %s as %s: %w", path, pre, err))
	}
	if err := fsys.Rename(tmp, path); err != nil {
		return fail(fmt.Errorf("storypoints/estlog: replacing %s: %w", path, err))
	}
	return res, prunePreCompact(dir, filepath.Base(path), now)
}

// keepsLastRecords reports a bead of the old log whose last record is not the
// same line in the rewrite.
func keepsLastRecords(old, rewrite []byte) error {
	oldLines, newLines := bytes.SplitAfter(old, []byte("\n")), bytes.SplitAfter(rewrite, []byte("\n"))
	newLast := lastIndex(newLines)
	for bead, i := range lastIndex(oldLines) {
		if j, ok := newLast[bead]; !ok || !bytes.Equal(oldLines[i], newLines[j]) {
			return fmt.Errorf("bead %s has no last record", bead)
		}
	}
	return nil
}

// prunePreCompact removes the pre-compact files of the log named base in dir
// whose stamp is more than 14 days before now. A name whose stamp does not parse
// is not one of ours and stays.
func prunePreCompact(dir, base string, now time.Time) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("storypoints/estlog: listing %s: %w", dir, err)
	}
	limit := now.Add(-14 * 24 * time.Hour)
	var errs []error
	for _, e := range entries {
		stamp, ok := strings.CutPrefix(e.Name(), base+".pre-compact-")
		if !ok {
			continue
		}
		if at, err := time.Parse(preCompactStamp, stamp); err != nil || !at.Before(limit) || !e.Type().IsRegular() {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			errs = append(errs, fmt.Errorf("storypoints/estlog: removing %s: %w", e.Name(), err))
		}
	}
	return errors.Join(errs...)
}

// lastIndex maps each bead of the log lines to the index of its last record line.
func lastIndex(lines [][]byte) map[string]int {
	last := map[string]int{}
	for i, line := range lines {
		if r := recordOf(line); r != nil {
			last[r.BeadID] = i
		}
	}
	return last
}

// recordOf decodes a log line as Read does; it is nil for a line that is not a
// record of a bead.
func recordOf(line []byte) *Record {
	var r *Record
	if json.Unmarshal(bytes.TrimSpace(line), &r) != nil || r == nil || r.BeadID == "" {
		return nil
	}
	return r
}

func heapInUse() uint64 {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapInuse
}

// countLines counts the lines of b, a final line with or without its newline.
func countLines(b []byte) int {
	n := bytes.Count(b, []byte("\n"))
	if len(b) > 0 && b[len(b)-1] != '\n' {
		n++
	}
	return n
}
