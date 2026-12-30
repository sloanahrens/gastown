package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/beadsql"
)

// eventsFullPageRows is the rows one page of a paged full export of the events
// table asks for. A cycle reads at most one page past its byte bound, so the
// page's rows bound how far it can overshoot: fewer rows keep that overshoot
// and the work one page plans small.
const eventsFullPageRows = 500

// eventsFullPageByteBound is the most stored event value bytes one statement of
// the full export reads. The server loads the stored values to compute the
// lengths and the cuts the export sends, so the page is split into chunks whose
// stored value bytes sum to at most this bound, and a row over it is read
// alone.
const eventsFullPageByteBound int64 = 128 << 20

// eventsFullCycleByteBound is the most stored event value bytes one cycle's full
// export reads: the stored lengths of old_value, new_value and comment, summed
// over the pages it appends. It is not a memory limit; it limits how much one
// cycle does, keeping the backup's memory rise within the measured cost. Once
// the appended pages reach it the pass stops in progress and a later cycle
// continues it, unless that page ended the table.
const eventsFullCycleByteBound int64 = 128 << 20

// errEventsPageBudget marks a paged events read refused because its time
// budget was spent, so a caller can tell it from any other failure with
// errors.Is.
var errEventsPageBudget = errors.New("the events export spent its budget")

// errEventsExportPartial marks a full events export that appended at least one
// page and stopped on its time budget or byte bound: the export is in progress
// and the next call resumes it from its checkpoint.
var errEventsExportPartial = errors.New("the events export is in progress")

// eventsExportPartialError carries the pass's FullStartedAt and the last complete export's rows; errors.Is matches errEventsExportPartial.
type eventsExportPartialError struct {
	FullStartedAt time.Time
	PriorRows     int
}

func (e eventsExportPartialError) Error() string        { return errEventsExportPartial.Error() }
func (e eventsExportPartialError) Is(target error) bool { return target == errEventsExportPartial }

// eventsPageReader is the readPage seam of exportEventsPagesWith for database
// db: each call reads the page after the bound it is given in chunks of at most
// eventsFullPageByteBound value bytes, planned from the page-size read first,
// and returns the rows in file order. The chunks are staged under the events
// export's own eventsIncomingDir and the stage is removed; a failed size read
// fails the page and sends no events statement. The page's statements, its size
// read and each chunk, share budget: each is given what the ones before it left
// on d.clk(), and a page with none left is refused before the next statement.
func (d *Daemon) eventsPageReader(db, dataDir string, budget time.Duration, exportTable jsonlTableExporter) func(afterCreatedAt, afterID string, limit int) ([]json.RawMessage, error) {
	return d.eventsPageReaderWithValueBytes(db, dataDir, budget, exportTable, nil)
}

// eventsPageReaderWithValueBytes is eventsPageReader and, when report is not
// nil, reports each page's sum of value_bytes once its read succeeds.
func (d *Daemon) eventsPageReaderWithValueBytes(db, dataDir string, budget time.Duration, exportTable jsonlTableExporter, report func(int64)) func(afterCreatedAt, afterID string, limit int) ([]json.RawMessage, error) {
	return func(afterCreatedAt, afterID string, limit int) ([]json.RawMessage, error) {
		if !validDBName.MatchString(db) {
			return nil, fmt.Errorf("events page reader: invalid database name %q", db)
		}
		// The stage is a fresh directory under the events export's own
		// eventsIncomingDir, which the next cycle's clearEventsScratchWith
		// removes whole. The paged read calls this serially and the exporter
		// replaces the shards it is given, so one name serves every chunk; a
		// stage a removal cannot delete is cleared with the export next cycle.
		repo, _ := JsonlBackupRepo(d.config.TownRoot, d.patrol())
		stage := filepath.Join(repo, db, eventsIncomingDir, "page")
		if err := os.MkdirAll(stage, 0755); err != nil {
			return nil, fmt.Errorf("%s: creating the events page stage: %w", db, err)
		}
		defer func() { _ = os.RemoveAll(stage) }()
		// statement ignores the budget it is called with: the page's budget is
		// what is left of it at the call, measured from the page's start.
		start := d.clk().Now()
		statement := func(table string, q beadsql.Query, dir, _ string, _ time.Duration) (int, error) {
			remaining := budget - d.clk().Now().Sub(start)
			if remaining <= 0 {
				return 0, fmt.Errorf("%s: the events page spent its %s budget before the next statement: %w", db, budget, errEventsPageBudget)
			}
			return exportTable(table, q, dir, dataDir, remaining)
		}
		// read sends one statement of the row walk to the stage and returns the staged rows, nil for none.
		read := func(q beadsql.Query) ([]json.RawMessage, error) {
			n, err := statement("events", q, stage, dataDir, budget)
			if err != nil {
				return nil, fmt.Errorf("%s: exporting the events page rows: %w", db, err)
			}
			if n == 0 {
				return nil, nil
			}
			rows, err := readStagedEvents(stage)
			if err != nil {
				return nil, fmt.Errorf("%s: reading the exported events page rows: %w", db, err)
			}
			return rows, nil
		}
		readPage := func(afterCreatedAt, afterID string, limit int) ([]json.RawMessage, error) {
			return WalkEventsRows(read, db, afterCreatedAt, afterID, limit)
		}
		var valueBytes int64
		readSizes := func() ([]int64, error) {
			sizes, err := d.eventsPageSizesReader(db, dataDir, budget, statement)(afterCreatedAt, afterID, limit)
			if err != nil {
				return nil, err
			}
			for _, size := range sizes {
				valueBytes += size
			}
			return sizes, nil
		}
		rows, err := readEventsPageByBytes(readSizes, readPage, afterCreatedAt, afterID, eventsFullPageByteBound, d.logger.Printf)
		if err == nil && report != nil {
			report(valueBytes)
		}
		return rows, err
	}
}

// exportEventsPagesWith writes dir's events export from a paged read: each page
// readPage returns is appended as it arrives, the keyset moves to the page's
// last row, and the read stops after a page shorter than pageRows. It returns
// the rows the export holds after the pass, and on an error the rows the pass
// has counted (a resumed pass starts from its checkpoint's rows).
//
// The pass records an in-progress state (FullStartedAt set, FullExportedAt
// zero) after the first page is read and before any shard is removed, and after
// each appended page with its rows, boundary and the same FullStartedAt; a
// failed state write stops the pass. Completion's final state replaces it.
//
// A ctx that is done before a page stops the read there, returning ctx.Err()
// with the rows written so far; the last page written left its state.
//
// The paged read replaces the export dir holds: a shard an older export left
// would otherwise be appended to, and the file would hold the rows of both. The
// first page is read before any shard is removed or written, so a first page
// that fails returns its error with dir untouched.
func (d *Daemon) exportEventsPagesWith(ctx context.Context, ops eventsExportOps, db, dir string, pageRows int, readPage func(afterCreatedAt, afterID string, limit int) ([]json.RawMessage, error)) (int, error) {
	return d.exportEventsPagesFromWith(ctx, ops, db, dir, pageRows, 0, "", "", nil, "", "", readPage, nil, nil)
}

// exportEventsPagesFromWith continues resume's in-progress pass from the row
// after resumeCreatedAt and resumeID when resume is non-nil, removing no shard
// and keeping its FullStartedAt; a nil resume starts fresh. After an append
// succeeds, onAppend receives the rows it added; a nil onAppend skips it.
// byteBound is the pass's value-byte bound, 0 for none; pageBytes reports the
// value bytes of the page just read, nil as zero. Once the pages this call
// appended reach byteBound, no further page is read and the call returns
// errEventsExportPartial, unless the appended page reached the table's last
// row (lastCreatedAt, lastID; both empty for no last row): it then returns the
// rows written and no error, reading no further page. At least one page is
// appended whatever its size. A pass can exceed the bound by at most the one
// page that crosses it, at most pageRows rows: the statement bound limits each
// statement, not the page, so a page of several chunks can hold more than that.
func (d *Daemon) exportEventsPagesFromWith(ctx context.Context, ops eventsExportOps, db, dir string, pageRows int, byteBound int64, lastCreatedAt, lastID string, resume *eventsExportState, resumeCreatedAt, resumeID string, readPage func(afterCreatedAt, afterID string, limit int) ([]json.RawMessage, error), onAppend func(rows int), pageBytes func() int64) (int, error) {
	if pageRows < 1 {
		return 0, fmt.Errorf("%s: an events page of %d rows cannot be read", db, pageRows)
	}
	paths, err := jsonlShardPaths(dir, "events")
	if err != nil {
		return 0, fmt.Errorf("%s: listing the events export: %w", db, err)
	}
	if err := ctx.Err(); err != nil {
		return 0, fmt.Errorf("%s: events: the paged read stopped after %d rows: %w", db, 0, err)
	}
	var state eventsExportState
	afterCreatedAt, afterID := "", ""
	written := 0
	if resume != nil {
		state, afterCreatedAt, afterID, written, paths = *resume, resumeCreatedAt, resumeID, resume.Rows, nil
	} else {
		// Read the old state before the new one replaces it: its rows are the
		// last complete export's, which this pass records as PriorRows.
		old, oldErr := readEventsExportState(dir)
		state = eventsExportState{Version: eventsExportStateVersion, FullStartedAt: d.clk().Now(), PriorRows: eventsPriorRows(old, oldErr)}
	}
	rows, err := readPage(afterCreatedAt, afterID, pageRows)
	if err != nil {
		return written, fmt.Errorf("%s: reading the events page after %q: %w", db, afterID, err)
	}
	if err := writeEventsExportStateWith(ops, dir, state); err != nil {
		return 0, fmt.Errorf("%s: recording the events export: %w", db, err)
	}
	for _, path := range paths {
		if err := ops.remove(path); err != nil {
			return 0, fmt.Errorf("%s: clearing %s: %w", db, filepath.Base(path), err)
		}
	}
	// The append needs a shard to append to, and a full read starts from an
	// empty file rather than an absent one.
	first := filepath.Join(dir, jsonlShardName("events", 1))
	if resume == nil {
		if err := ops.writeFile(first, nil, 0644); err != nil {
			return 0, fmt.Errorf("%s: creating %s: %w", db, filepath.Base(first), err)
		}
	}

	var appendedBytes int64
	for {
		pageCreatedAt, pageID := "", ""
		if len(rows) > 0 {
			createdAt, id, err := eventsPageKeyset(rows[len(rows)-1])
			if err != nil {
				return written, fmt.Errorf("%s: %w", db, err)
			}
			pageCreatedAt, pageID = createdAt, id
			// A full page that ends where it was read from is never followed
			// by a shorter one, so the loop would not end.
			if len(rows) == pageRows && afterID != "" && !eventsRowLess(eventsRow{createdAt: afterCreatedAt, id: afterID}, eventsRow{createdAt: createdAt, id: id}) {
				return written, fmt.Errorf("%s: the page ending at (%s, %s) does not move the keyset (%s, %s) on", db, createdAt, id, afterCreatedAt, afterID)
			}
			n, err := appendEventRowsWith(ops, dir, rows, &state, jsonlEventsShardMaxBytes, jsonlShardHardLimit)
			if err != nil {
				return written, fmt.Errorf("%s: appending the events page ending at (%s, %s): %w", db, createdAt, id, err)
			}
			written += n
			if pageBytes != nil {
				appendedBytes += pageBytes()
			}
			if onAppend != nil {
				onAppend(n)
			}
			afterCreatedAt, afterID = createdAt, id
			if err := writeEventsExportStateWith(ops, dir, state); err != nil {
				return written, fmt.Errorf("%s: recording the events export: %w", db, err)
			}
		}
		if len(rows) < pageRows {
			return written, nil
		}
		if byteBound > 0 && appendedBytes >= byteBound {
			if lastCreatedAt != "" || lastID != "" {
				if !eventsRowLess(eventsRow{createdAt: pageCreatedAt, id: pageID}, eventsRow{createdAt: lastCreatedAt, id: lastID}) {
					return written, nil
				}
			}
			return written, fmt.Errorf("%s: the events export reached its %d-byte bound: %w", db, byteBound, eventsExportPartialError{FullStartedAt: state.FullStartedAt, PriorRows: state.PriorRows})
		}
		if err := ctx.Err(); err != nil {
			return written, fmt.Errorf("%s: events: the paged read stopped after %d rows: %w", db, written, err)
		}
		rows, err = readPage(afterCreatedAt, afterID, pageRows)
		if err != nil {
			return written, fmt.Errorf("%s: reading the events page after %q: %w", db, afterID, err)
		}
	}
}

// eventsLastRow reads the events table's newest row through exportTable as
// event_last, into a stage of its own that is removed after the read. An empty
// table returns no keys. A read with no budget left, a failed read, or staged
// rows that do not match the count it reported or are more than one is an error
// naming the database and the events table.
func (d *Daemon) eventsLastRow(db, dataDir string, budget time.Duration, exportTable jsonlTableExporter) (createdAt, id string, err error) {
	if !validDBName.MatchString(db) {
		return "", "", fmt.Errorf("events last row: invalid database name %q", db)
	}
	if budget <= 0 {
		return "", "", fmt.Errorf("%s: the last-row read of the events table has no budget left", db)
	}
	repo, _ := JsonlBackupRepo(d.config.TownRoot, d.patrol())
	stage := filepath.Join(repo, db, eventsIncomingDir, "last")
	if err := os.MkdirAll(stage, 0755); err != nil {
		return "", "", fmt.Errorf("%s: creating the events last-row stage: %w", db, err)
	}
	defer func() { _ = os.RemoveAll(stage) }()
	n, err := exportTable("event_last", beadsql.BackupEventsLast(db), stage, dataDir, budget)
	if err != nil {
		return "", "", fmt.Errorf("%s: reading the last row of the events table: %w", db, err)
	}
	paths, err := jsonlShardPaths(stage, "event_last")
	if err != nil {
		return "", "", fmt.Errorf("%s: reading the last row of the events table: %w", db, err)
	}
	var lines []string
	for _, path := range paths {
		got, err := readEventLines(path)
		if err != nil {
			return "", "", fmt.Errorf("%s: reading the last row of the events table: %w", db, err)
		}
		lines = append(lines, got...)
	}
	if n != len(lines) || len(lines) > 1 {
		return "", "", fmt.Errorf("%s: the last-row read of the events table reported %d rows and staged %d, want at most one", db, n, len(lines))
	}
	if len(lines) == 0 {
		return "", "", nil
	}
	createdAt, id, err = eventsPageKeyset(json.RawMessage(lines[0]))
	if err != nil {
		return "", "", fmt.Errorf("%s: the last row of the events table: %w", db, err)
	}
	return createdAt, id, nil
}

// exportEventsFullPaged replaces dir's events export with a read of the whole
// events table in pages of pageRows. byteBound is the pass's value-byte bound,
// 0 for none, handed to the page loop: a call stops in progress once its
// appended pages reach it, unless that page was the table's last. budget is
// the whole time that read may
// run, as it is for a single read: the last-row read and each page are given
// what is left of it, and a read with none left is refused. The read also stops
// before a page when the daemon's context is done; a Daemon built without one
// (tests) has only its budget to end it.
//
// The events table's last row is read before the first page, and guardEventsEnd
// refuses a short page that ends before it, so a filtered or mis-keyed read
// cannot pass as the end of the table. A failed last-row read reads no page.
//
// A resumable checkpoint (eventsResumePoint) continues its pass; every refusal
// logs the database and reason and starts fresh from the first row.
//
// A read that stops or fails returns the error and leaves the export partial,
// as exportEventsPagesFromWith does; a call that appended at least one page and
// stopped on the budget or the byte bound matches errEventsExportPartial,
// while one that appended no page returns its ordinary error. The backup cycle
// unstages a database whose export failed, so its committed copy stays.
//
// Each call that appended a page logs one line when it ends: the database, the
// pages appended, their rows, the sum of their value_bytes and the byte bound.
func (d *Daemon) exportEventsFullPaged(ops eventsExportOps, db, dir, dataDir string, budget time.Duration, pageRows int, byteBound int64, exportTable jsonlTableExporter) (int, error) {
	n, _, err := d.exportEventsFullPagedWithResume(ops, db, dir, dataDir, budget, pageRows, byteBound, exportTable)
	return n, err
}

// exportEventsFullPagedWithResume is exportEventsFullPaged and reports whether
// the pass continued a checkpoint. byteBound, the pass's value-byte bound (0
// for none), is handed to the page loop. It asks eventsResumePoint for the
// resume point: an accepted point continues the pass from the row after it,
// removing no shard and keeping its FullStartedAt; every refusal logs the
// database and reason and starts a fresh pass from the first row.
func (d *Daemon) exportEventsFullPagedWithResume(ops eventsExportOps, db, dir, dataDir string, budget time.Duration, pageRows int, byteBound int64, exportTable jsonlTableExporter) (int, bool, error) {
	var counts struct {
		pages, rows int
		valueBytes  int64
	}
	defer func() {
		if counts.pages > 0 {
			d.logger.Printf("jsonl_git_backup: %s/events: full export appended %d pages, %d rows, %d value bytes, byte bound %d", db, counts.pages, counts.rows, counts.valueBytes, byteBound)
		}
	}()
	var pageValueBytes int64
	ctx := d.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	start := d.clk().Now()
	lastCreatedAt, lastID, err := d.eventsLastRow(db, dataDir, budget-d.clk().Now().Sub(start), exportTable)
	if err != nil {
		return 0, false, err
	}
	st, createdAt, id, ok, reason := eventsResumePoint(dir)
	var resume *eventsExportState
	resumeCreatedAt, resumeID := "", ""
	prior := 0
	if ok {
		resume, resumeCreatedAt, resumeID, prior = st, createdAt, id, st.Rows
	} else {
		d.logger.Printf("jsonl_git_backup: %s/events: starting the full export from the first row: %s", db, reason)
	}
	fullStartedAt := d.clk().Now()
	if ok {
		fullStartedAt = st.FullStartedAt
	}
	n, err := d.exportEventsPagesFromWith(ctx, ops, db, dir, pageRows, byteBound, lastCreatedAt, lastID, resume, resumeCreatedAt, resumeID, guardEventsEnd(func(afterCreatedAt, afterID string, limit int) ([]json.RawMessage, error) {
		remaining := budget - d.clk().Now().Sub(start)
		if remaining <= 0 {
			return nil, fmt.Errorf("the events full export spent its %s budget: %w", budget, errEventsPageBudget)
		}
		return d.eventsPageReaderWithValueBytes(db, dataDir, remaining, exportTable, func(n int64) { pageValueBytes = n })(afterCreatedAt, afterID, limit)
	}, lastCreatedAt, lastID), func(rows int) {
		counts.pages++
		counts.rows += rows
		counts.valueBytes += pageValueBytes
	}, func() int64 { return pageValueBytes })
	if err != nil && n > prior && (errors.Is(err, errEventsPageBudget) || d.clk().Now().Sub(start) >= budget) {
		priorState, priorErr := readEventsExportState(dir)
		return n, ok, fmt.Errorf("%s: %d rows so far, started %s: %w: %w", db, n, fullStartedAt.UTC().Format(time.RFC3339), eventsExportPartialError{FullStartedAt: fullStartedAt, PriorRows: eventsPriorRows(priorState, priorErr)}, err)
	}
	return n, ok, err
}
