package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/dashboard"
)

// The Usage panel's reader: the per-record files the usage scan writes under
// <townRoot>/.runtime/usage, folded by AggregateUsage into the payload the page
// draws. The panel only reads - no child process, no bead - which is what lets
// the hub poll it on the same minute its other slow readers use.
//
// The records directory holds about 1700 files, one per bead and kind, so a
// poll must not re-open them: a record is decoded once per mtime, and the files
// no list on the page can reach are never opened at all.

const (
	// usageRecordsSubdir holds the scan's per-record files: <bead>.work.json
	// and <bead>.om.json, plus one per deep-review run.
	usageRecordsSubdir = "beads"
	// usageUnmatchedFile holds one line per transcript session the scan matched
	// to no bead.
	usageUnmatchedFile = "unmatched.jsonl"
	// usageRecordsExt is the only extension the reader opens.
	usageRecordsExt = ".json"
	// usageStaleRecord is how old a record file may be and still be read for the
	// panel's own lists. The Over20 list reaches back seven days, so an older
	// file cannot change one number the page draws, and leaving it unopened is
	// most of what keeps a poll of a 1700-file directory cheap.
	usageStaleRecord = 8 * 24 * time.Hour
	// usageMonthRecord is how old a record file may be and still be read for the
	// Claude plan's API-equivalent figures, whose month reaches back to the
	// first of the billing month: a calendar month is at most 31 days, and the
	// extra day covers a record that ends on the boundary itself.
	usageMonthRecord = 32 * 24 * time.Hour
	// usageRowsLimit caps one poll's read of the usage_records rows. A read that
	// fills it is refused rather than folded: the rows that fell off the cap are
	// the window's oldest, so a total built from them would be short without
	// saying so (the claude_plan rows keep the same cap, gt-u9dsir).
	usageRowsLimit = 20000
	// usageRowsTimeout bounds one poll's read of the usage_records rows, so a bd
	// that hangs cannot hold a poller. It is dashboardSpendTimeout, the bound the
	// dashboard's external command reads share.
	usageRowsTimeout = dashboardSpendTimeout
	// usageRowsKeepFor is how old a kept row read may be and still answer a read.
	usageRowsKeepFor = 50 * time.Second
	// The reasons a panel's row reading is unavailable. Each names the cause in
	// fixed words, so no output of the row store reaches the page.
	usageRowsReadReason     = "the usage_records rows could not be read"
	usageRowsTimedOutReason = "the usage_records read timed out"
	usageRowsCapReason      = "the usage_records read filled its cap, so the window's start is not in the rows"
)

// usageRowsRead reads the town's usage_records rows built at or after since, up
// to limit, newest built first. It is the beads store's ReadUsageRecords; the
// context carries the read's deadline.
type usageRowsRead func(ctx context.Context, since time.Time, limit int) ([]beads.UsageRecordRow, error)

// dashUsageReader reads the usage scan's records. dir is the usage root, so the
// reading and its cache are testable against a temp directory; the cache holds
// each file's last decode, keyed by path, and a file the directory no longer
// holds leaves with it.
//
// The rows are read first and the files fold in beside them: a row outlives the
// file path a later bead removes, so a record filed only as a row still counts.
//
// Two of the hub's pollers read through it - the Usage panel's day and the plan
// line's month - and each runs on its own goroutine, so the cache is guarded by
// mu (gt-d8sem).
type dashUsageReader struct {
	dir string
	// rows reads the usage_records rows. Nil until withRows wires it; with no
	// rows the reader folds the files alone.
	rows usageRowsRead
	// rowsTimeout bounds one row read. newDashUsageReader sets usageRowsTimeout.
	rowsTimeout time.Duration
	mu          sync.Mutex
	// cache is guarded by mu.
	cache map[string]usageCached
	// keptSince, keptAt and keptRows are the last successful row read, under mu.
	keptSince, keptAt time.Time
	keptRows          []beads.UsageRecordRow
	// rowsMu serializes a row read with the kept check that answers it.
	rowsMu sync.Mutex
}

// usageKey is a record's identity in the records directory: one file per bead
// and kind, so a row for one kind never hides a file of the other.
type usageKey struct {
	bead, kind string
}

// usageKeyOf is the identity of rec.
func usageKeyOf(rec dashboard.UsageRecord) usageKey {
	return usageKey{bead: rec.Bead, kind: rec.Kind}
}

// usageCached is one record file as it was when last read.
type usageCached struct {
	modTime time.Time
	rec     dashboard.UsageRecord
}

func newDashUsageReader(townRoot string) *dashUsageReader {
	return &dashUsageReader{
		dir:         filepath.Join(townRoot, ".runtime", "usage"),
		rowsTimeout: usageRowsTimeout,
		cache:       map[string]usageCached{},
	}
}

// withRows wires the town's usage_records rows into the reader.
func (r *dashUsageReader) withRows(rows usageRowsRead) *dashUsageReader {
	r.rows = rows
	return r
}

// newDashboardUsageReader is the hub's usage reader: the record files with the
// town's usage_records rows wired in.
func newDashboardUsageReader(townRoot string) *dashUsageReader {
	return newDashUsageReader(townRoot).withRows(dashboardUsageRows(townRoot))
}

// dashboardUsageRows reads the town's usage_records rows through the town's beads
// store, the store the seat-end and om-review writers file them in.
func dashboardUsageRows(townRoot string) usageRowsRead {
	client := beads.New(townRoot)
	return func(ctx context.Context, since time.Time, limit int) ([]beads.UsageRecordRow, error) {
		return client.ReadUsageRecords(ctx, since, limit)
	}
}

// read is the panel's whole reading. A row read that fails, or that cannot be
// taken whole, falls back to the files alone and the panel carries the reason in
// its Note, so a slow or down store never blanks the panel. A records directory
// that cannot be listed is an unavailable panel: "nothing ran today" and "the
// records could not be read" are different things to tell the operator.
func (r *dashUsageReader) read(now time.Time) *dashboard.Usage {
	since := now.Add(-usageStaleRecord)
	rows, note := r.rowRecords(since, now)
	entries, err := r.entries()
	if err != nil {
		return unavailableUsage(err)
	}
	recs := r.merge(rows, entries, since)
	u := dashboard.AggregateUsage(recs, now, r.unmatched())
	u.AsOf = usageAsOf(recs)
	u.Note = note
	return &u
}

// rowRecords is the usage_records rows built at or after since, as the records
// they hold, newest built first. Nil and no reason when no row store is wired.
// A reason, with nil records, says why the rows cannot be taken whole: the read
// failed or ran past rowsTimeout, or it filled usageRowsLimit. The panel's read
// then draws the files alone and shows the reason, while the plan's month draws
// no figure. The reason is fixed text, never the store's own output, since that
// can carry a secret.
//
// A whole read is kept for usageRowsKeepFor and answers a read at now that asks
// for a since it covers; a failed, timed out or capped read is not kept.
func (r *dashUsageReader) rowRecords(since, now time.Time) ([]dashboard.UsageRecord, string) {
	if r.rows == nil {
		return nil, ""
	}
	r.rowsMu.Lock()
	defer r.rowsMu.Unlock()
	if rows, ok := r.answerFromKept(since, now); ok {
		return dedupeUsageRows(rows), ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), r.rowsTimeout)
	defer cancel()
	rows, err := r.rows(ctx, since, usageRowsLimit)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, usageRowsTimedOutReason
		}
		return nil, usageRowsReadReason
	}
	if len(rows) == usageRowsLimit {
		return nil, usageRowsCapReason
	}
	r.mu.Lock()
	r.keptSince, r.keptAt, r.keptRows = since.Truncate(time.Second), now, rows
	r.mu.Unlock()
	return dedupeUsageRows(rows), ""
}

// answerFromKept is the kept rows built at or after since, when the kept read is
// young at now and covers since; since is cut to the second, as the store reads it.
// It returns false with no rows when there is no kept read, when now is before the
// kept read or it is usageRowsKeepFor old, or when since reaches back before the
// kept read's own since: the read then goes to the store.
func (r *dashUsageReader) answerFromKept(since, now time.Time) ([]beads.UsageRecordRow, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if age := now.Sub(r.keptAt); r.keptAt.IsZero() || age < 0 || age >= usageRowsKeepFor {
		return nil, false
	}
	since = since.Truncate(time.Second)
	if since.Before(r.keptSince) {
		return nil, false
	}
	rows := slices.DeleteFunc(slices.Clone(r.keptRows), func(row beads.UsageRecordRow) bool {
		return row.BuiltAt.Before(since)
	})
	return rows, true
}

// usageKeptRow is a row dedupeUsageRows keeps: its record and the sessions it
// counts.
type usageKeptRow struct {
	rec      dashboard.UsageRecord
	sessions map[string]bool
}

// dedupeUsageRows is the records of rows, newest built first, each session
// counted once. A row that shares a session with an earlier (newer) kept row of
// its bead and kind is dropped: each write files the bead's whole record as of
// that run (gt-27kuyd), so the newer row holds every session the older one does
// and the older is superseded, and a session is never two runs. A row with no
// sessions claims no session that could overlap, so it is dropped only when an
// earlier sessionless row of its bead and kind is the same record; otherwise it
// is kept.
func dedupeUsageRows(rows []beads.UsageRecordRow) []dashboard.UsageRecord {
	kept := make(map[usageKey][]usageKeptRow, len(rows))
	recs := make([]dashboard.UsageRecord, 0, len(rows))
	for _, row := range rows {
		key := usageKeyOf(row.Record)
		sessions := make(map[string]bool, len(row.Sessions))
		for _, s := range row.Sessions {
			sessions[s] = true
		}
		if len(sessions) == 0 {
			if usageRowRepeats(kept[key], row.Record) {
				continue
			}
		} else if usageRowSharesSession(kept[key], sessions) {
			continue
		}
		kept[key] = append(kept[key], usageKeptRow{rec: row.Record, sessions: sessions})
		recs = append(recs, row.Record)
	}
	return recs
}

// usageRowSharesSession says an earlier kept row of the same bead and kind counts
// one of sessions.
func usageRowSharesSession(kept []usageKeptRow, sessions map[string]bool) bool {
	for _, k := range kept {
		for s := range sessions {
			if k.sessions[s] {
				return true
			}
		}
	}
	return false
}

// usageRowRepeats says a sessionless row of rec is already kept: an earlier kept
// row of its bead and kind that counts no session and is the same record.
func usageRowRepeats(kept []usageKeptRow, rec dashboard.UsageRecord) bool {
	for _, k := range kept {
		if len(k.sessions) == 0 && reflect.DeepEqual(k.rec, rec) {
			return true
		}
	}
	return false
}

// merge is the record set both readers fold: rows first, then each file record
// whose bead and kind no row holds. A row wins over the file of the same bead
// and kind, so that record is never counted twice.
func (r *dashUsageReader) merge(rows []dashboard.UsageRecord, entries []os.DirEntry, since time.Time) []dashboard.UsageRecord {
	held := make(map[usageKey]bool, len(rows))
	recs := make([]dashboard.UsageRecord, 0, len(rows)+len(entries))
	for _, rec := range rows {
		held[usageKeyOf(rec)] = true
		recs = append(recs, rec)
	}
	for _, rec := range r.records(entries, since) {
		if !held[usageKeyOf(rec)] {
			recs = append(recs, rec)
		}
	}
	return recs
}

// entries lists the records directory. Once a row store is wired a directory
// that is not there is no entries rather than an error, since the rows outlive
// the files; without one, a directory that is not there is the error.
func (r *dashUsageReader) entries() ([]os.DirEntry, error) {
	entries, err := os.ReadDir(r.recordsDir())
	if err != nil && r.rows != nil && errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return entries, err
}

// unavailableUsage is the panel when the records directory cannot be listed. A
// directory that is not there is the cluster's absence of the usage scan, named
// by its reason; any other failure, such as a directory the process cannot read,
// is a failed read and carries no reason.
func unavailableUsage(err error) *dashboard.Usage {
	if errors.Is(err, fs.ErrNotExist) {
		return &dashboard.Usage{Unavailable: true, Reason: dashboard.NotInClusterReason}
	}
	return &dashboard.Usage{Unavailable: true}
}

// absent says the records directory is not there at all, the test the Claude
// plan reader makes before it draws its own absence. Any other stat failure is
// not absence, so it is not reported as one.
func (r *dashUsageReader) absent() bool {
	_, err := os.Stat(r.recordsDir())
	return errors.Is(err, fs.ErrNotExist)
}

// monthRecords is the record set the Claude plan's API-equivalent figures are
// computed from: the same rows and files the panel reads, reaching back far
// enough to hold the whole billing month. A row read that cannot be taken whole,
// or a records directory that cannot be listed, is nil, which the plan reader
// draws as no figure at all rather than as a month of no spend. A reader with no
// row store wired folds the files alone, since the files are its only source.
func (r *dashUsageReader) monthRecords(now time.Time) []dashboard.UsageRecord {
	since := now.Add(-usageMonthRecord)
	rows, reason := r.rowRecords(since, now)
	if reason != "" {
		return nil
	}
	entries, err := r.entries()
	if err != nil {
		return nil
	}
	return r.merge(rows, entries, since)
}

// recordsDir is where the scan writes one record per bead and kind.
func (r *dashUsageReader) recordsDir() string {
	return filepath.Join(r.dir, usageRecordsSubdir)
}

// records decodes the directory's record files whose mtime is at or after since,
// leaving older ones unopened. A file the scan wrote badly becomes the zero
// record the aggregate counts as Skipped, so it costs the panel a count and
// never its page.
//
// Two readers reach into this directory at once - the panel's day and the plan's
// month - and they share the cache rather than each keeping their own: a file
// either has decoded is served from the cache to the other even when it is out
// of that one's reach, so the wider reader costs the narrower one no re-decodes.
// The cache is dropped only for files the directory no longer holds.
func (r *dashUsageReader) records(entries []os.DirEntry, since time.Time) []dashboard.UsageRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	dir := r.recordsDir()
	recs := make([]dashboard.UsageRecord, 0, len(entries))
	live := make(map[string]bool, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), usageRecordsExt) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		live[path] = true
		info, err := e.Info()
		if err != nil {
			continue
		}
		modTime := info.ModTime()
		rec, ok := r.cached(path, modTime)
		if !ok {
			if modTime.Before(since) {
				continue
			}
			rec = r.decode(path)
			r.cache[path] = usageCached{modTime: modTime, rec: rec}
		}
		if modTime.Before(since) {
			continue
		}
		recs = append(recs, rec)
	}
	for path := range r.cache {
		if !live[path] {
			delete(r.cache, path)
		}
	}
	return recs
}

// cached is the file's last decode, when the file is still the one at this
// mtime. A decode that failed is cached like any other, so a corrupt file is
// opened once rather than on every poll.
func (r *dashUsageReader) cached(path string, modTime time.Time) (dashboard.UsageRecord, bool) {
	c, ok := r.cache[path]
	return c.rec, ok && c.modTime.Equal(modTime)
}

// decode reads and parses one record file. A read or parse failure is the zero
// record - no bead, no end time - which the aggregate counts as Skipped.
func (r *dashUsageReader) decode(path string) dashboard.UsageRecord {
	b, err := os.ReadFile(path)
	if err != nil {
		return dashboard.UsageRecord{}
	}
	var rec dashboard.UsageRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return dashboard.UsageRecord{}
	}
	return rec
}

// unmatched counts the lines of unmatched.jsonl: one per transcript session the
// scan matched to no bead. A file that is not there counts none, since the
// count annotates the day's payload rather than being it.
func (r *dashUsageReader) unmatched() int {
	b, err := os.ReadFile(filepath.Join(r.dir, usageUnmatchedFile))
	if err != nil {
		return 0
	}
	n := 0
	for _, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}

// usageAsOf is how fresh the records are, as the page draws it: the newest
// instant the panel's records end at, which is the instant AggregateUsage
// windows them by, in UTC RFC 3339. Empty when there is no record: a record
// with no end time is no instant, so it never moves the stamp. Only the value is
// provided; the page decides when it has gone stale.
func usageAsOf(recs []dashboard.UsageRecord) string {
	var newest time.Time
	for _, rec := range recs {
		if rec.End.After(newest) {
			newest = rec.End
		}
	}
	if newest.IsZero() {
		return ""
	}
	return newest.UTC().Format(time.RFC3339)
}
