package metrics

import (
	"compress/gzip"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/config"
)

// The events archive is the Dolt events table exported for analysis: one gzip
// CSV per database under one directory, each with a header and one row per
// event. The file names are events-<database>.csv.gz, or the daemon's dated
// events-<database>-<UTC date>.csv.gz; the constants below name the file-name
// parts and the dedupe window. LoadBeadChangesArchive documents what the names
// mean and how the rows roll up to one BeadChangeRow per bead.

const (
	eventsArchivePrefix = "events-"
	eventsArchiveSuffix = ".csv.gz"

	// archiveDedupeWindow is how far back before the newest row counted an
	// archive file re-reads, mirroring internal/daemon's eventsArchiveLookback
	// (gt-7nxj4). An event id can only repeat inside it, so the loader keeps
	// dedupe state to one window of rows instead of every id of the archive.
	archiveDedupeWindow = 24 * time.Hour
)

// archiveDatePart is the UTC date the daemon appends to a dated events file's
// database name: eight digits, as in events-gastown-20261102.csv.gz.
var archiveDatePart = regexp.MustCompile(`^\d{8}$`)

// archiveEventTypes are the event_type values the rollup accepts; any other
// names a row it does not understand, which it refuses rather than count as
// nothing.
var archiveEventTypes = map[string]bool{
	"updated":          true,
	"label_added":      true,
	"label_removed":    true,
	"status_changed":   true,
	"closed":           true,
	"created":          true,
	"dependency_added": true,
	"reopened":         true,
	"claimed":          true,
	"commented":        true,
}

// archiveTextFields are the new_value keys that make an updated row a text
// update: the fields that carry the bead's prose.
var archiveTextFields = []string{"description", "design", "acceptance_criteria", "notes"}

// archiveRequiredColumns are the events columns the rollup needs. The id is the
// events row's key, which decides whether a row is already counted from another
// file. The comment is carried by the export and ignored here.
var archiveRequiredColumns = []string{"issue_id", "event_type", "actor", "old_value", "new_value", "created_at", "id"}

// BeadChangeColumns is the header WriteBeadChangesCSV writes, in column order.
var BeadChangeColumns = []string{
	"database",
	"issue_id",
	"created_at",
	"first_update_at",
	"closed_at",
	"claimed_at",
	"reopened_count",
	"update_count",
	"text_update_count",
	"label_added_count",
	"label_removed_count",
	"distinct_actor_count",
	"seconds_from_created_to_first_text_update",
}

// BeadChangeRow is one bead's change history from the events archive: when it
// was created, first updated, claimed and last closed, what changed, and the
// description it was filed with. That description is held in memory for the
// shape and spec joins only; WriteBeadChangesCSV does not write it. A stamp the
// archive does not carry is empty, and SecondsFromCreatedToFirstTextUpdate is
// nil when no update changed the bead's text or its creation time is unknown,
// so neither reads as zero.
type BeadChangeRow struct {
	Database                            string
	IssueID                             string
	CreatedAt                           string
	FirstUpdateAt                       string
	ClosedAt                            string
	ClaimedAt                           string
	ReopenedCount                       int
	UpdateCount                         int
	TextUpdateCount                     int
	LabelAddedCount                     int
	LabelRemovedCount                   int
	DistinctActorCount                  int
	SecondsFromCreatedToFirstTextUpdate *int
	FirstFiledDescription               string
}

// LoadBeadChangesArchive reads every events archive file directly under dir of
// fsys and returns one BeadChangeRow per database and issue id, sorted by
// database then issue id. A file is events-<database>.csv.gz or the daemon's
// dated events-<database>-<UTC date>.csv.gz; a trailing dash and exactly eight
// digits is a date, never part of the database name. An event id already
// counted from another file is counted once, and every repeat is reported as
// one Dropped line. A row it cannot parse is recorded in dropped and the other
// rows still load; a file it cannot read is recorded as failed, and the rows
// that did load are returned beside an error naming that file. A directory that
// cannot be listed is an error, since no rows there does not mean no changes
// were archived.
//
// Only the files this load failed count against it: a caller may share one
// Dropped between loaders.
func LoadBeadChangesArchive(fsys fs.FS, dir string, dropped *Dropped) ([]BeadChangeRow, error) {
	if fsys == nil {
		return nil, errors.New("events archive: nil filesystem")
	}
	if dropped == nil {
		dropped = &Dropped{}
	}
	failedBefore := len(dropped.Failed)
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, fmt.Errorf("events archive: listing %s: %w", dir, err)
	}
	whole := archiveWholeExports(entries)
	aggs := make(map[string]*beadChangeAgg)
	seen := make(map[string]map[string]time.Time)
	newest := make(map[string]time.Time)
	var repeats archiveRepeats
	for _, entry := range entries {
		if !isArchiveFile(entry) {
			continue
		}
		name := entry.Name()
		filePath := path.Join(dir, name)
		database, ok := archiveFileDatabase(name)
		if !ok {
			dropped.Fail("archive:"+filePath, "file name names no database")
			continue
		}
		ids := seen[database]
		if ids == nil {
			ids = make(map[string]time.Time)
			seen[database] = ids
		}
		if !whole[database] {
			pruneArchiveSeen(ids, newest[database])
		}
		if at := readEventsArchiveFile(fsys, filePath, database, aggs, ids, dropped, &repeats); at.After(newest[database]) {
			newest[database] = at
		}
	}
	rows := make([]BeadChangeRow, 0, len(aggs))
	for _, agg := range aggs {
		rows = append(rows, agg.finish())
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Database != rows[j].Database {
			return rows[i].Database < rows[j].Database
		}
		return rows[i].IssueID < rows[j].IssueID
	})
	if repeats.count > 0 {
		dropped.Add(repeats.source, repeats.reason())
	}
	if failed := dropped.Failed[failedBefore:]; len(failed) > 0 {
		return rows, fmt.Errorf("events archive: %d file(s) not read in full, rows are partial: %s",
			len(failed), strings.Join(failed, ", "))
	}
	return rows, nil
}

// MetricsArchiveDir returns the directory the metrics extract reads the
// daemon's history archive from for the town at townRoot: the
// patrols.scheduled_maintenance.archive_dir the daemon config names, which the
// scheduled maintenance cycle writes its dated events files into. An unset
// directory means the archive is off, and no default path is invented for it; a
// config that cannot be read is an error, so the bead-change table never reads
// a directory nobody named.
func MetricsArchiveDir(townRoot string) (string, error) {
	cfg, err := config.LoadDaemonPatrolConfig(config.DaemonPatrolConfigPath(townRoot))
	if errors.Is(err, config.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("metrics archive dir: %w", err)
	}
	if cfg == nil || cfg.Patrols == nil {
		return "", nil
	}
	return cfg.Patrols.ScheduledMaintenance.ParseArchiveDir()
}

// archiveFileDatabase returns the database an events archive file belongs to:
// events-<db>.csv.gz, or events-<db>-<8-digit UTC date>.csv.gz. The date is
// parsed from the right, so a database name that extends a shorter one is never
// mistaken for it. A database part that is empty or starts or ends with a dash
// is ambiguous — the dash cannot be told from the separator around it — so it
// reports false, as it does for a name holding no database.
func archiveFileDatabase(name string) (string, bool) {
	stem := archiveFileStem(name)
	if archiveFileDated(name) {
		stem = stem[:strings.LastIndex(stem, "-")]
	}
	if stem == "" || strings.HasPrefix(stem, "-") || strings.HasSuffix(stem, "-") {
		return "", false
	}
	return stem, true
}

// archiveFileStem is an archive file's name between its prefix and its suffix.
func archiveFileStem(name string) string {
	return strings.TrimSuffix(strings.TrimPrefix(name, eventsArchivePrefix), eventsArchiveSuffix)
}

// archiveFileDated reports whether an archive file name carries the daemon's
// UTC date, as events-<db>-<date>.csv.gz does.
func archiveFileDated(name string) bool {
	stem := archiveFileStem(name)
	i := strings.LastIndex(stem, "-")
	return i >= 0 && archiveDatePart.MatchString(stem[i+1:])
}

// isArchiveFile reports whether an entry is an archive file the loader reads.
func isArchiveFile(entry fs.DirEntry) bool {
	name := entry.Name()
	return !entry.IsDir() && strings.HasPrefix(name, eventsArchivePrefix) && strings.HasSuffix(name, eventsArchiveSuffix)
}

// archiveWholeExports lists the databases the directory holds an undated
// events-<db>.csv.gz export of. That export is the whole table, and a directory
// that also holds dated files can repeat any of its rows, so the loader keeps
// every id it counts for such a database: the lookback window is a promise only
// the daemon's dated archive keeps (gt-7nxj4).
func archiveWholeExports(entries []fs.DirEntry) map[string]bool {
	whole := make(map[string]bool)
	for _, entry := range entries {
		if !isArchiveFile(entry) {
			continue
		}
		if database, ok := archiveFileDatabase(entry.Name()); ok && !archiveFileDated(entry.Name()) {
			whole[database] = true
		}
	}
	return whole
}

// pruneArchiveSeen drops the ids of events older than the window an archive
// file re-reads. newest is the database's newest row counted before this file,
// never the file about to be read: its rows may run hours past a repeat it also
// carries.
func pruneArchiveSeen(seen map[string]time.Time, newest time.Time) {
	if newest.IsZero() {
		return
	}
	windowStart := newest.Add(-archiveDedupeWindow)
	for id, at := range seen {
		if at.Before(windowStart) {
			delete(seen, id)
		}
	}
}

// archiveRepeats is the load's count of rows that repeated an event id counted
// earlier, with the first one's place. The archive's lookback overlap makes a
// repeat expected, so the load reports one Dropped line for all of them rather
// than one per row, which a re-import would grow to the archive's size.
type archiveRepeats struct {
	count   int
	source  string
	row     int
	eventID string
}

func (r *archiveRepeats) add(source string, row int, eventID string) {
	if r.count == 0 {
		r.source, r.row, r.eventID = source, row, eventID
	}
	r.count++
}

// reason is the load's one Dropped line: where the first repeat was, and how
// many rows in all repeated an earlier event.
func (r *archiveRepeats) reason() string {
	reason := fmt.Sprintf("row %d: event id %s is already counted from another file", r.row, r.eventID)
	if r.count > 1 {
		reason += fmt.Sprintf("; %d rows in all repeated an earlier event", r.count)
	}
	return reason
}

// beadChangeAgg is one bead's counts and earliest stamps while its rows are
// folded in. The text is the archive's own, so a stamp the report writes is the
// one the event carried rather than a reformatted copy.
type beadChangeAgg struct {
	database              string
	issueID               string
	createdAt             time.Time
	createdAtText         string
	fallbackCreatedAt     time.Time
	fallbackCreatedAtText string
	firstUpdateAt         time.Time
	firstUpdateAtText     string
	closedAt              time.Time
	closedAtText          string
	claimedAt             time.Time
	claimedAtText         string
	firstTextUpdateAt     time.Time
	descriptionAt         time.Time
	descriptionText       string
	descriptionSet        bool
	reopenedCount         int
	updateCount           int
	textUpdateCount       int
	labelAddedCount       int
	labelRemovedCount     int
	actors                map[string]struct{}
}

// finish renders the aggregate as the row the archive publishes.
func (a *beadChangeAgg) finish() BeadChangeRow {
	row := BeadChangeRow{
		Database:              a.database,
		IssueID:               a.issueID,
		CreatedAt:             a.createdAtText,
		FirstUpdateAt:         a.firstUpdateAtText,
		ClosedAt:              a.closedAtText,
		ClaimedAt:             a.claimedAtText,
		ReopenedCount:         a.reopenedCount,
		UpdateCount:           a.updateCount,
		TextUpdateCount:       a.textUpdateCount,
		LabelAddedCount:       a.labelAddedCount,
		LabelRemovedCount:     a.labelRemovedCount,
		DistinctActorCount:    len(a.actors),
		FirstFiledDescription: a.descriptionText,
	}
	created := a.createdAt
	if created.IsZero() {
		created = a.fallbackCreatedAt
		row.CreatedAt = a.fallbackCreatedAtText
	}
	if !created.IsZero() && !a.firstTextUpdateAt.IsZero() {
		seconds := int(a.firstTextUpdateAt.Sub(created) / time.Second)
		row.SecondsFromCreatedToFirstTextUpdate = &seconds
	}
	return row
}

// readEventsArchiveFile reads one gzip CSV and folds its rows into aggs,
// returning the newest created_at it counted. seen holds the event ids already
// counted for the database, and repeats counts the rows that repeated one.
func readEventsArchiveFile(fsys fs.FS, path, database string, aggs map[string]*beadChangeAgg, seen map[string]time.Time, dropped *Dropped, repeats *archiveRepeats) time.Time {
	source := "archive:" + path
	f, err := fsys.Open(path)
	if err != nil {
		dropped.Fail(source, fmt.Sprintf("opening: %v", err))
		return time.Time{}
	}
	// The file is only read, and a gzip checksum failure surfaces from Read at
	// the end of the stream, not from either Close.
	defer func() { _ = f.Close() }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		dropped.Fail(source, fmt.Sprintf("not gzip: %v", err))
		return time.Time{}
	}
	defer func() { _ = zr.Close() }()
	return readEventsArchiveCSV(csv.NewReader(zr), source, database, aggs, seen, dropped, repeats)
}

// readEventsArchiveCSV reads the header and every record of one archive file
// and returns the newest created_at it counted. A row whose id seen already
// holds was counted already, in this file or an earlier one: repeats records it
// for the load's one-line report and the row is not folded in again. Every row
// counted has an id, since parseArchiveEvent refuses an empty one, so every
// event is matched across files by its key.
func readEventsArchiveCSV(r *csv.Reader, source, database string, aggs map[string]*beadChangeAgg, seen map[string]time.Time, dropped *Dropped, repeats *archiveRepeats) time.Time {
	header, err := r.Read()
	if err != nil {
		dropped.Fail(source, fmt.Sprintf("header: %v", err))
		return time.Time{}
	}
	columns := make(map[string]int, len(header))
	for i, name := range header {
		columns[strings.TrimSpace(name)] = i
	}
	var missing []string
	for _, name := range archiveRequiredColumns {
		if _, ok := columns[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		dropped.Fail(source, "header is missing columns: "+strings.Join(missing, ", "))
		return time.Time{}
	}
	var newest time.Time
	for n := 2; ; n++ {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			return newest
		}
		if err != nil {
			// encoding/csv reports a malformed record — a wrong field count, a
			// stray quote — as a *csv.ParseError, which is one bad record, not
			// a failed stream: the reader carries on after it (an unterminated
			// quoted field runs to the next quote, or the file's end), so the
			// row is dropped and the rows the reader can still read load. Any
			// other read error — a truncated gzip, an unreadable stream — is
			// returned by every later call, so the file stops there and is
			// recorded as failed rather than looped over.
			var parseErr *csv.ParseError
			if errors.As(err, &parseErr) {
				dropped.Add(source, fmt.Sprintf("row %d: %v", n, err))
				continue
			}
			dropped.Fail(source, fmt.Sprintf("row %d: %v; later rows not read", n, err))
			return newest
		}
		ev, err := parseArchiveEvent(rec, columns)
		if err != nil {
			dropped.Add(source, fmt.Sprintf("row %d: %v", n, err))
			continue
		}
		if _, counted := seen[ev.id]; counted {
			repeats.add(source, n, ev.id)
			continue
		}
		seen[ev.id] = ev.at
		if ev.at.After(newest) {
			newest = ev.at
		}
		agg := aggs[database+"\x00"+ev.issue]
		if agg == nil {
			agg = &beadChangeAgg{database: database, issueID: ev.issue, actors: map[string]struct{}{}}
			aggs[database+"\x00"+ev.issue] = agg
		}
		agg.apply(ev)
	}
}

// archiveEvent is one events row as the rollup reads it: the fields it counts
// and, for an updated row, the changed fields the new_value object names and
// the issue the old_value object describes.
type archiveEvent struct {
	id      string
	issue   string
	kind    string
	actor   string
	at      time.Time
	atText  string
	changed map[string]json.RawMessage
	old     map[string]json.RawMessage
	// oldCreatedAt is the creation stamp inside old_value, parsed so an
	// unreadable one refuses the row rather than being skipped.
	oldCreatedAt time.Time
}

// parseArchiveEvent validates one CSV record and decodes the JSON the rollup
// needs from it. A record outside the archive's shape is an error naming the
// field, so a Dropped entry says which part failed.
func parseArchiveEvent(rec []string, columns map[string]int) (archiveEvent, error) {
	cell := func(name string) string {
		i := columns[name]
		if i >= len(rec) {
			return ""
		}
		return rec[i]
	}
	ev := archiveEvent{
		id:     strings.TrimSpace(cell("id")),
		issue:  strings.TrimSpace(cell("issue_id")),
		kind:   strings.TrimSpace(cell("event_type")),
		actor:  strings.TrimSpace(cell("actor")),
		atText: strings.TrimSpace(cell("created_at")),
	}
	if ev.issue == "" {
		return archiveEvent{}, errors.New("empty issue_id")
	}
	if ev.id == "" {
		// The id is the row's key: without one an event cannot be matched
		// against a repeat in another file, so it is refused like any other
		// row outside the archive's shape.
		return archiveEvent{}, errors.New("empty id")
	}
	if !archiveEventTypes[ev.kind] {
		return archiveEvent{}, fmt.Errorf("unknown event_type %q", ev.kind)
	}
	at, err := parseArchiveTimestamp(ev.atText)
	if err != nil {
		return archiveEvent{}, fmt.Errorf("created_at %q: %w", ev.atText, err)
	}
	ev.at = at
	if ev.kind != "updated" {
		return ev, nil
	}
	newValue := cell("new_value")
	if err := json.Unmarshal([]byte(newValue), &ev.changed); err != nil || ev.changed == nil {
		// A JSON null decodes without error but names no changed fields, so it
		// is not the object the archive writes for an update.
		return archiveEvent{}, errors.New("new_value is not a JSON object")
	}
	if oldValue := strings.TrimSpace(cell("old_value")); oldValue != "" {
		if err := json.Unmarshal([]byte(oldValue), &ev.old); err != nil || ev.old == nil {
			return archiveEvent{}, errors.New("old_value is not a JSON object")
		}
		// Both fields are read as strings: description becomes the row's filed
		// description, created_at the creation stamp when no created event
		// exists. A value of another JSON type, or a created_at that is not a
		// stamp, is corrupt, not empty.
		for _, name := range []string{"description", "created_at"} {
			raw, ok := ev.old[name]
			if !ok {
				continue
			}
			var s string
			if err := json.Unmarshal(raw, &s); err != nil {
				return archiveEvent{}, fmt.Errorf("old_value.%s is not a string", name)
			}
		}
		if created := archiveStringField(ev.old, "created_at"); created != "" {
			at, err := parseArchiveTimestamp(created)
			if err != nil {
				return archiveEvent{}, fmt.Errorf("old_value.created_at %q: invalid timestamp", created)
			}
			ev.oldCreatedAt = at
		}
	}
	return ev, nil
}

// parseArchiveTimestamp parses the export's date form — a Dolt DATETIME or an
// ISO 8601 stamp — as UTC when it carries no zone.
func parseArchiveTimestamp(ts string) (time.Time, error) {
	if t, err := ParseTS(ts); err == nil {
		return t, nil
	}
	for _, layout := range []string{"2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05"} {
		if t, err := time.ParseInLocation(layout, ts, time.UTC); err == nil {
			return t, nil
		}
	}
	return time.Time{}, errors.New("invalid timestamp")
}

// apply folds ev into the aggregate: counts, the earliest stamp of each kind,
// and the latest close, since a bead closed and reopened is closed at its last
// close. An empty actor names no one and is left out of the distinct count.
func (a *beadChangeAgg) apply(ev archiveEvent) {
	if ev.actor != "" {
		a.actors[ev.actor] = struct{}{}
	}
	switch ev.kind {
	case "created":
		if a.createdAtText == "" || ev.at.Before(a.createdAt) {
			a.createdAt = ev.at
			a.createdAtText = ev.atText
		}
	case "updated":
		a.updateCount++
		if a.firstUpdateAtText == "" || ev.at.Before(a.firstUpdateAt) {
			a.firstUpdateAt = ev.at
			a.firstUpdateAtText = ev.atText
		}
		if archiveHasTextField(ev.changed) {
			a.textUpdateCount++
			if a.firstTextUpdateAt.IsZero() || ev.at.Before(a.firstTextUpdateAt) {
				a.firstTextUpdateAt = ev.at
			}
		}
		if _, changesDescription := ev.changed["description"]; changesDescription {
			if !a.descriptionSet || ev.at.Before(a.descriptionAt) {
				a.descriptionSet = true
				a.descriptionAt = ev.at
				a.descriptionText = archiveStringField(ev.old, "description")
			}
		}
		// The fallback is the earliest creation stamp the old_value rows carry,
		// not the first one the file happens to list: rows may be out of order.
		if !ev.oldCreatedAt.IsZero() {
			if a.fallbackCreatedAtText == "" || ev.oldCreatedAt.Before(a.fallbackCreatedAt) {
				a.fallbackCreatedAt = ev.oldCreatedAt
				a.fallbackCreatedAtText = archiveStringField(ev.old, "created_at")
			}
		}
	case "claimed":
		if a.claimedAtText == "" || ev.at.Before(a.claimedAt) {
			a.claimedAt = ev.at
			a.claimedAtText = ev.atText
		}
	case "closed":
		if a.closedAtText == "" || ev.at.After(a.closedAt) {
			a.closedAt = ev.at
			a.closedAtText = ev.atText
		}
	case "reopened":
		a.reopenedCount++
	case "label_added":
		a.labelAddedCount++
	case "label_removed":
		a.labelRemovedCount++
	}
}

// archiveHasTextField reports whether the changed fields name one of the bead's
// prose fields.
func archiveHasTextField(fields map[string]json.RawMessage) bool {
	for _, name := range archiveTextFields {
		if _, ok := fields[name]; ok {
			return true
		}
	}
	return false
}

// archiveStringField returns the named field of a decoded JSON object as a
// string, empty when the field is absent or not a JSON string.
func archiveStringField(fields map[string]json.RawMessage, name string) string {
	raw, ok := fields[name]
	if !ok {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}

// WriteBeadChangesCSV writes rows to w as a CSV with one header row, ordered by
// database then issue id and then by the remaining cells, so the same rows in
// any input order produce byte-identical output. The file holds counts, stamps
// and ids only: no bead text is written, so the description a bead was filed
// with never reaches it.
//
// When dropped names a failed source, the writer refuses and writes nothing:
// rows from that source are missing from rows, and a CSV that silently leaves
// out a database would read as complete. Pass the log the load recorded into,
// not one shared with other loaders; dropped may be nil when the rows did not
// come from an archive load.
func WriteBeadChangesCSV(w io.Writer, rows []BeadChangeRow, dropped *Dropped) error {
	if dropped != nil && len(dropped.Failed) > 0 {
		return fmt.Errorf("bead changes csv: partial archive would publish as complete, unreadable: %s",
			strings.Join(dropped.Failed, ", "))
	}
	sorted := append([]BeadChangeRow(nil), rows...)
	sort.SliceStable(sorted, func(i, j int) bool { return beadChangeLess(sorted[i], sorted[j]) })
	if err := writeRecord(w, BeadChangeColumns); err != nil {
		return fmt.Errorf("bead changes csv header: %w", err)
	}
	for i, row := range sorted {
		if err := writeRecord(w, beadChangeCells(row)); err != nil {
			return fmt.Errorf("bead changes csv row %d: %w", i+2, err)
		}
	}
	return nil
}

// beadChangeCells returns row's cells in BeadChangeColumns order.
func beadChangeCells(row BeadChangeRow) []string {
	seconds := ""
	if row.SecondsFromCreatedToFirstTextUpdate != nil {
		seconds = strconv.Itoa(*row.SecondsFromCreatedToFirstTextUpdate)
	}
	return []string{
		row.Database,
		row.IssueID,
		row.CreatedAt,
		row.FirstUpdateAt,
		row.ClosedAt,
		row.ClaimedAt,
		strconv.Itoa(row.ReopenedCount),
		strconv.Itoa(row.UpdateCount),
		strconv.Itoa(row.TextUpdateCount),
		strconv.Itoa(row.LabelAddedCount),
		strconv.Itoa(row.LabelRemovedCount),
		strconv.Itoa(row.DistinctActorCount),
		seconds,
	}
}

// beadChangeLess orders rows by database and issue id; rows that agree on both
// are ordered by every cell, so a repeated row cannot make the output depend on
// the input order.
func beadChangeLess(a, b BeadChangeRow) bool {
	ca, cb := beadChangeCells(a), beadChangeCells(b)
	for i := range ca {
		if ca[i] != cb[i] {
			return ca[i] < cb[i]
		}
	}
	return false
}
