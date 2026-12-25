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
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/jev/battery"
	"github.com/steveyegge/gastown/internal/lock"
)

const (
	// submissionSubjectLimit caps the commit subjects a record holds.
	submissionSubjectLimit = 20
	// submissionNumstatLimit caps the numstat lines a record holds.
	submissionNumstatLimit = 80
	// submissionLogBound is the first-sight log's size past which an append trims it.
	submissionLogBound = 8 << 20
)

// SubmissionRecord is the first-sight record of one submission: what was
// submitted, and the commits the landing worker read from its clone at that
// moment, kept because the branch is pruned at landing.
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
	// Subjects are the commit subjects on target..head, newest first, at
	// most submissionSubjectLimit. Empty when the clone could not read them.
	Subjects []string `json:"subjects,omitempty"`
	// Numstat is `git diff --numstat` for target..head, at most
	// submissionNumstatLimit lines. Written only with Subjects.
	Numstat string `json:"numstat,omitempty"`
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

// SubmissionGit reads a submission's commits from the rig's clone.
// *git.Git is the production one.
type SubmissionGit interface {
	CommitMessages(base, head string) ([]git.CommitMessage, error)
	DiffNumstat(base, head string) (string, error)
	// FetchBranch brings a branch's objects into the clone, bounded by git's
	// remote-query timeout, so a first-sight read can see a head the clone
	// lacks (gt-d87ubg).
	FetchBranch(remote, branch string) error
}

var _ SubmissionGit = (*git.Git)(nil)

// SubmissionRecorder writes a submission's first-sight record the first time the
// landing worker sees it. It is not safe for concurrent use: one goroutine calls
// it.
type SubmissionRecorder struct {
	// Path is the first-sight log, SubmissionsSeenPath in production.
	Path string
	// Git reads the commits, from the rig's clone the landing worker lands
	// through: a polecat's branch is in it from the moment the polecat pushes.
	Git SubmissionGit
	// Remote is the remote whose target branch the commits are read against,
	// the ref the landing merges onto. Empty means origin.
	Remote string
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
	// Warn reports a clone read that failed, so a record written without its
	// commits is visible in the daemon log, and a trim that failed. Nil drops
	// the report.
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
// from the log once, so a recorded submission reads no commits. A failed read
// fetches the work's branch once, because a submission can land in the pass
// that first sees it, before the landing's own fetch (gt-d87ubg); a record
// without commits stays the fallback when the fetch or the second read fails,
// its warning naming the step that failed (gt-mttq2m).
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
	base := r.remote() + "/" + w.Target
	msgs, err := r.Git.CommitMessages(base, w.Head)
	if err != nil && fetchableBranch(w.Branch) {
		// The submission can land in the pass that first sees it, before the
		// landing's own fetch, so fetch the work's branch once and read
		// again. The error the warning reports names the step that failed, so
		// the daemon log says which one lost the commits (gt-mttq2m).
		if ferr := r.Git.FetchBranch(r.remote(), w.Branch); ferr != nil {
			err = fmt.Errorf("the fetch of %s failed: %w", w.Branch, ferr)
		} else if msgs, err = r.Git.CommitMessages(base, w.Head); err != nil {
			err = fmt.Errorf("the commits still cannot be read after the fetch: %w", err)
		}
	}
	if err != nil {
		r.warnf("%s: first-sight record written without commits, they could not be read: %v", w.BeadID, err)
	} else if subjects := commitSubjects(msgs); len(subjects) > 0 {
		out, err := r.Git.DiffNumstat(base, w.Head)
		if err != nil {
			// A record holds subjects with their stat or neither.
			r.warnf("%s: first-sight record written without commits, the stat could not be read: %v", w.BeadID, err)
		} else {
			rec.Subjects = subjects
			rec.Numstat = firstLines(out, submissionNumstatLimit)
		}
	}
	if err := battery.Append(r.Path, rec); err != nil {
		return false, fmt.Errorf("appending to %s: %w", r.Path, err)
	}
	r.keys[key] = true
	// The record is on file, so a failed trim is a warning like the other
	// reads this function can lose, never Record's error: the caller would
	// read that error as a submission it could not record.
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

// fetchableBranch reports whether branch can be handed to git fetch as a plain
// branch name rather than read as a refspec or an option. The branch is
// agent-written in the bead's READY TO LAND note, and a colon is a refspec
// destination that writes a ref in the landing clone while a leading dash is
// an option (gt-d87ubg).
func fetchableBranch(branch string) bool {
	if branch == "" || branch == "@" || strings.HasPrefix(branch, "-") ||
		strings.HasPrefix(branch, "/") || strings.HasSuffix(branch, "/") ||
		strings.HasSuffix(branch, ".") || strings.Contains(branch, "..") ||
		strings.Contains(branch, "//") || strings.Contains(branch, "@{") {
		return false
	}
	for _, r := range branch {
		if r <= ' ' || r == 0x7f || strings.ContainsRune(`~^:?*[\`, r) {
			return false
		}
	}
	return true
}

func (r *SubmissionRecorder) remote() string {
	if r.Remote == "" {
		return "origin"
	}
	return r.Remote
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

// commitSubjects returns the first line of each message, newest first, at most
// submissionSubjectLimit. Nil when there are none.
func commitSubjects(msgs []git.CommitMessage) []string {
	var out []string
	for _, m := range msgs {
		if len(out) == submissionSubjectLimit {
			break
		}
		subject, _, _ := strings.Cut(strings.TrimSpace(m.Message), "\n")
		out = append(out, strings.TrimSpace(subject))
	}
	return out
}

// firstLines keeps at most n lines of s, with no trailing newline.
func firstLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n")
}
