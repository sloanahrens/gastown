package land

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/jev/battery"
	"github.com/steveyegge/gastown/internal/lock"
)

const (
	// submissionLogBound is the first-sight log's size past which an append trims it.
	submissionLogBound = 8 << 20
)

// SubmissionRecord is the first-sight record of one submission: what was
// submitted and when the landing worker first saw it. It holds no commit text.
// A line written before the commit fields were dropped still decodes, and its
// subjects and stat are ignored.
type SubmissionRecord struct {
	// SeenAt is when the landing worker first saw the submission.
	SeenAt time.Time `json:"seen_at"`
	Bead   string    `json:"bead"`
	Rig    string    `json:"rig"`
	Branch string    `json:"branch"`
	Head   string    `json:"head"`
	Target string    `json:"target"`
	// Submitted is the READY TO LAND block's time, zero when the block has
	// none.
	Submitted time.Time `json:"submitted,omitzero"`
}

// SubmissionsSeenFile is the name of the first-sight log under the town's jev
// runtime directory.
const SubmissionsSeenFile = "submissions-seen.jsonl"

// SubmissionsSeenPath is the first-sight log: one record per submission, written
// by the landing worker. A landing reads its first-sight time from it, and the
// dashboard the submitted branch.
func SubmissionsSeenPath(townRoot string) string {
	return filepath.Join(townRoot, constants.DirRuntime, "jev", SubmissionsSeenFile)
}

// ReadSubmissionRecords returns every record in the log at path, oldest first.
// A missing log is empty, and a line that does not parse is skipped.
func ReadSubmissionRecords(path string) ([]SubmissionRecord, error) {
	return ReadRecentSubmissionRecords(path, math.MaxInt)
}

// FirstSeenIn answers when the host first saw a bead's submission at a head,
// from the first-sight log at path. The answer is the oldest record for the
// key, because that is the first sight; a bead and head with no record answers
// zero and no error, and the caller must read that as "the host saw nothing",
// not as a time (gt-8yk78).
func FirstSeenIn(path string) func(bead, head string) (time.Time, error) {
	return func(bead, head string) (time.Time, error) {
		recs, err := ReadSubmissionRecords(path)
		if err != nil {
			return time.Time{}, fmt.Errorf("reading the first-sight log: %w", err)
		}
		var seen time.Time
		for _, rec := range recs {
			if rec.Bead != bead || rec.Head != head {
				continue
			}
			if seen.IsZero() || rec.SeenAt.Before(seen) {
				seen = rec.SeenAt
			}
		}
		return seen, nil
	}
}

// ReadRecentSubmissionRecords returns the newest n records in the log at path,
// oldest first. A missing log is empty, and a line that does not parse is
// skipped before the n are taken.
func ReadRecentSubmissionRecords(path string, n int) ([]SubmissionRecord, error) {
	var recs []SubmissionRecord
	if err := battery.ReadRecent(path, n, &recs); err != nil {
		return nil, err
	}
	return recs, nil
}

// TrimSubmissionRecords drops the oldest half of the log's lines at path, and
// returns how many it dropped. A kept line is copied byte for byte, so the
// record shape never changes. A line is kept or dropped by its place alone,
// whether or not it parses.
//
// The trim reads, chooses and rewrites under the lock Append takes, and keeps
// the newer half of the lines it reads there. The lock is not held from the
// caller's own append, so the guarantee is this: in-process, the record just
// appended is in the kept half. Across processes it is kept unless more
// records than that half are appended between the append and the trim; the
// kept half of an 8 MiB log is thousands of records.
//
// The log is rewritten in place, under the lock Append takes. Every reader and
// writer locks the log's own inode, so the lock excludes all of them only while
// the log stays that inode. A rename over the log would leave an Append that
// had already opened the old inode holding a lock nobody else takes.
func TrimSubmissionRecords(path string) (int, error) {
	// FlockAcquire creates a missing lock file at 0644, and the log is 0600,
	// so a missing log is left alone before the lock is taken.
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	unlock, err := lock.FlockAcquire(path)
	if err != nil {
		return 0, fmt.Errorf("locking %s: %w", path, err)
	}
	defer unlock()

	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("opening %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	// The whole log is read before a byte is written back, so the rewrite
	// never overwrites a line it has not read. Lines have no length cap: a
	// record over a scanner's limit would stop the trim, and the log could
	// then never shrink.
	var lines [][]byte
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			lines = append(lines, line)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, fmt.Errorf("reading %s: %w", path, err)
		}
	}
	drop := len(lines) / 2
	if drop == 0 {
		return 0, nil
	}
	var kept bytes.Buffer
	for _, line := range lines[drop:] {
		kept.Write(line)
	}
	if _, err := f.WriteAt(kept.Bytes(), 0); err != nil {
		return 0, fmt.Errorf("writing the trimmed log: %w", err)
	}
	if err := f.Truncate(int64(kept.Len())); err != nil {
		return 0, fmt.Errorf("trimming %s: %w", path, err)
	}
	return drop, nil
}

// SubmissionKey names one submission by its bead and head, so a resubmission at
// a new head is a new submission.
func SubmissionKey(bead, head string) string {
	return bead + " " + head
}

// SubmissionRecorder writes a submission's first-sight record the first time the
// landing worker sees it. The record is the work's own fields, so the recorder
// reads no git. It is not safe for concurrent use: one goroutine calls it.
type SubmissionRecorder struct {
	// Path is the first-sight log, SubmissionsSeenPath in production.
	Path string
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
	// Warn reports a trim that failed, so it is visible in the daemon log. Nil
	// drops the report.
	Warn func(format string, args ...any)
	// trim drops the older half of the log's records. Nil means
	// TrimSubmissionRecords.
	trim func(path string) (int, error)
	// bound is the log's size past which an append trims it. Zero means
	// submissionLogBound.
	bound int64

	keys   map[string]bool
	loaded bool
}

// Record writes w's first-sight record unless one already exists for its bead
// and head, and reports whether it wrote one. The keys already written are read
// from the log once. A failed read or append returns its error and writes
// nothing, so the next pass tries it again. A failed trim is a warning, never
// Record's error: the record is on file by then, and the caller would read an
// error as a submission it could not record.
func (r *SubmissionRecorder) Record(w Work) (bool, error) {
	if !r.loaded {
		recs, err := ReadSubmissionRecords(r.Path)
		if err != nil {
			return false, fmt.Errorf("reading %s: %w", r.Path, err)
		}
		r.keys = make(map[string]bool, len(recs))
		for _, rec := range recs {
			r.keys[SubmissionKey(rec.Bead, rec.Head)] = true
		}
		r.loaded = true
	}
	key := SubmissionKey(w.BeadID, w.Head)
	if r.keys[key] {
		return false, nil
	}

	rec := SubmissionRecord{
		SeenAt:    r.now(),
		Bead:      w.BeadID,
		Rig:       w.Rig,
		Branch:    w.Branch,
		Head:      w.Head,
		Target:    w.Target,
		Submitted: w.Submitted,
	}
	if err := battery.Append(r.Path, rec); err != nil {
		return false, fmt.Errorf("appending to %s: %w", r.Path, err)
	}
	r.keys[key] = true
	// The record is on file, so a failed trim is a warning, never Record's
	// error: the caller would read that error as a submission it could not
	// record.
	if err := r.trimOverBound(); err != nil {
		r.warnf("%s: first-sight record written, the log could not be trimmed: %v", w.BeadID, err)
	}
	return true, nil
}

// trimOverBound drops the older half of the log's records once the log is over
// its bound: half the records, and about half the bytes when records are of
// similar size. A log it cannot size is an error.
func (r *SubmissionRecorder) trimOverBound() error {
	bound := int64(submissionLogBound)
	if r.bound != 0 {
		bound = r.bound
	}
	info, err := os.Stat(r.Path)
	if err != nil {
		return fmt.Errorf("sizing %s: %w", r.Path, err)
	}
	if info.Size() <= bound {
		return nil
	}
	trim := TrimSubmissionRecords
	if r.trim != nil {
		trim = r.trim
	}
	if _, err := trim(r.Path); err != nil {
		return fmt.Errorf("trimming the first-sight log: %w", err)
	}
	return nil
}

func (r *SubmissionRecorder) warnf(format string, args ...any) {
	if r.Warn != nil {
		r.Warn(format, args...)
	}
}

func (r *SubmissionRecorder) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}
