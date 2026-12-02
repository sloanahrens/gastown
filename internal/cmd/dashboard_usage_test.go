package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/dashboard"
)

// The reader's clock: every fixture file below is written against this instant.
var usageReaderNow = time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)

// usageTestDir is a town root whose usage records directory exists and is
// empty. The reader resolves <root>/.runtime/usage from the root alone, so the
// fixtures are the same files the scan writes.
func usageTestDir(t *testing.T) (root, records string) {
	t.Helper()
	root = t.TempDir()
	records = filepath.Join(root, ".runtime", "usage", usageRecordsSubdir)
	if err := os.MkdirAll(records, 0o755); err != nil {
		t.Fatal(err)
	}
	return root, records
}

// usageRecordBody is one scan file: a complete polecat record ending at end,
// with the fields the panel adds up.
func usageRecordBody(bead, kind, class string, end time.Time, wallS int64) string {
	return fmt.Sprintf(`{"bead":%q,"kind":%q,"class":%q,"rig":"gastown","seat":null,`+
		`"complete":true,"start":%q,"end":%q,"wall_s":%d,"est_cost_usd":0.5,`+
		`"models":{"deepseek-flash":{"calls":4,"input":100,"output":20,"cache_creation":0,`+
		`"cache_read":0,"est_cost_usd":0.5}},`+
		`"totals":{"calls":4,"input":100,"output":20,"cache_creation":0,"cache_read":0,`+
		`"uncached":120},"subagents":{"calls":0,"share":0,"uncached":0},`+
		`"activity":{"tool_calls":9,"edits":1,"test_runs":2,"failed_test_runs":0}}`,
		bead, kind, class,
		end.Add(-time.Minute).UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339), wallS)
}

// writeUsageRecord writes one file into the records directory, aged by age, and
// returns its path.
func writeUsageRecord(t *testing.T, records, name, body string, age time.Duration) string {
	t.Helper()
	path := filepath.Join(records, name)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	setUsageMtime(t, path, usageReaderNow.Add(-age))
	return path
}

// setUsageMtime dates a file, so a fixture's age is the reader's clock's rather
// than the test run's.
func setUsageMtime(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// writeUsageState writes the retired scan's state file, dated at, so a test can
// show that the panel no longer reads its mtime.
func writeUsageState(t *testing.T, usageRoot string, at time.Time) {
	t.Helper()
	path := filepath.Join(usageRoot, "state.json")
	if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	setUsageMtime(t, path, at)
}

// The reading the panel draws: the records the scan wrote, the scan's own
// state file and the sessions it could not match, and nothing that is not a
// record.
func TestUsageReaderAggregatesTheRecordsDirectory(t *testing.T) {
	t.Parallel()

	root, records := usageTestDir(t)
	writeUsageRecord(t, records, "gt-a.work.json",
		usageRecordBody("gt-a", "work", "polecat", usageReaderNow.Add(-time.Hour), 300), time.Hour)
	writeUsageRecord(t, records, "gt-b.om.json",
		usageRecordBody("gt-b", "om", "om-review", usageReaderNow.Add(-2*time.Hour), 600), 2*time.Hour)
	// A file the scan did not write: the reader opens only .json records.
	writeUsageRecord(t, records, "scan.log", "not a record", time.Hour)

	usageRoot := filepath.Dir(records)
	writeUsageState(t, usageRoot, usageReaderNow.Add(-3*time.Hour))
	unmatched := "one session\nanother session\n\n"
	if err := os.WriteFile(filepath.Join(usageRoot, usageUnmatchedFile), []byte(unmatched), 0o644); err != nil {
		t.Fatal(err)
	}

	u := newDashUsageReader(root).read(usageReaderNow)

	if u.Unavailable {
		t.Fatalf("a readable directory came back unavailable: %+v", u)
	}
	if u.Window != "24h" {
		t.Errorf("window = %q, want 24h", u.Window)
	}
	if got := len(u.TopBeads); got != 2 {
		t.Errorf("top beads = %d, want the two records: %+v", got, u.TopBeads)
	}
	if len(u.ByClassModel) != 2 {
		t.Errorf("class totals = %+v, want one row per class and model", u.ByClassModel)
	}
	// The state file is the retired scan's, and its mtime is three hours old:
	// the panel's stamp is the newest record's end instead.
	if want := usageReaderNow.Add(-time.Hour).UTC().Format(time.RFC3339); u.AsOf != want {
		t.Errorf("as of = %q, want the newest record's end %q", u.AsOf, want)
	}
	if u.Unmatched != 2 {
		t.Errorf("unmatched = %d, want the file's two sessions", u.Unmatched)
	}
}

// AsOf is how fresh the panel's records are: the newest instant a merged record
// ends at. The retired scan's state file no longer feeds it, so an old state
// file beside new records stamps the records, and a state file with no records
// stamps nothing.
func TestDashboardUsageAsOfIsTheNewestRecord(t *testing.T) {
	t.Parallel()

	older := usageReaderNow.Add(-5 * time.Hour)
	newer := usageReaderNow.Add(-time.Hour)
	for _, tc := range []struct {
		name    string
		ends    []time.Time
		stateAt time.Time
		want    string
	}{
		{
			name:    "the newer of two records stamps the panel",
			ends:    []time.Time{older, newer},
			stateAt: usageReaderNow.Add(-30 * 24 * time.Hour),
			want:    newer.UTC().Format(time.RFC3339),
		},
		{
			name:    "no record leaves the stamp empty",
			stateAt: usageReaderNow.Add(-time.Minute),
			want:    "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			root, records := usageTestDir(t)
			for i, end := range tc.ends {
				bead := fmt.Sprintf("gt-%c", 'a'+rune(i))
				writeUsageRecord(t, records, bead+".work.json",
					usageRecordBody(bead, "work", "polecat", end, 300), usageReaderNow.Sub(end))
			}
			writeUsageState(t, filepath.Dir(records), tc.stateAt)

			if got := newDashUsageReader(root).read(usageReaderNow).AsOf; got != tc.want {
				t.Errorf("as of = %q, want %q", got, tc.want)
			}
		})
	}
}

// The plan's month reaches further back than any list the panel draws, so its
// records come through the same cache: a file either reader decoded is served to
// the other, and the panel's own day still leaves the month's older files out of
// its folds.
func TestUsageReaderSharesItsCacheWithThePlansMonth(t *testing.T) {
	t.Parallel()

	root, records := usageTestDir(t)
	writeUsageRecord(t, records, "gt-recent.work.json",
		usageRecordBody("gt-recent", "work", "polecat", usageReaderNow.Add(-time.Hour), 300), time.Hour)
	writeUsageRecord(t, records, "gt-old.work.json",
		usageRecordBody("gt-old", "work", "polecat", usageReaderNow.Add(-20*24*time.Hour), 300), 20*24*time.Hour)

	r := newDashUsageReader(root)

	// The month reaches the file the panel's own day leaves unopened.
	if month := r.monthRecords(usageReaderNow); len(month) != 2 {
		t.Fatalf("the plan's record set = %d records, want the day's and the month-old one: %+v", len(month), month)
	}
	// The panel still folds only its own window, and the month's file stays in
	// the shared cache rather than leaving with the day's read.
	u := r.read(usageReaderNow)
	if len(u.TopBeads) != 1 || u.TopBeads[0].Bead != "gt-recent" {
		t.Errorf("the panel's day = %+v, want only the recent record", u.TopBeads)
	}
	if len(r.cache) != 2 {
		t.Errorf("the cache holds %d files, want both: the reader that drew the day dropped what the month had opened", len(r.cache))
	}
}

// A records directory that cannot be listed is no record set at all, which the
// plan reader draws as no figure rather than as a month of no spend.
func TestUsageReaderTellsNoRecordsFromAnEmptyMonth(t *testing.T) {
	t.Parallel()

	if recs := newDashUsageReader(t.TempDir()).monthRecords(usageReaderNow); recs != nil {
		t.Errorf("a missing records directory gave %d records, want nil", len(recs))
	}
	root, _ := usageTestDir(t)
	if recs := newDashUsageReader(root).monthRecords(usageReaderNow); recs == nil || len(recs) != 0 {
		t.Errorf("an empty records directory gave %v, want an empty set", recs)
	}
}

// A reader with no row store wired folds the record files alone for the plan's
// month: the files are its only source, so the absence of rows is not an
// incomplete read.
func TestUsageReaderWithoutRowsFoldsTheFiles(t *testing.T) {
	t.Parallel()

	root, records := usageTestDir(t)
	writeUsageRecord(t, records, "gt-a.work.json",
		usageRecordBody("gt-a", "work", "polecat", usageReaderNow.Add(-time.Hour), 300), time.Hour)

	recs := newDashUsageReader(root).monthRecords(usageReaderNow)
	if got := findUsageRecords(recs, "gt-a", dashboard.UsageKindWork); len(got) != 1 || got[0].WallS != 300 {
		t.Fatalf("gt-a work records = %+v, want the file's record with wall 300", got)
	}
}

// A file too old for any list the page draws is left unopened. The observable
// is the skipped count: an unreadable file the reader opens is counted, so an
// ancient one that is not counted was never opened.
func TestUsageReaderLeavesOldFilesUnopened(t *testing.T) {
	t.Parallel()

	root, records := usageTestDir(t)
	writeUsageRecord(t, records, "gt-fresh.work.json",
		usageRecordBody("gt-fresh", "work", "polecat", usageReaderNow.Add(-time.Hour), 300), time.Hour)
	writeUsageRecord(t, records, "gt-bad.work.json", `{"bead":`, time.Hour)
	writeUsageRecord(t, records, "gt-old.om.json", `{"bead":`, 9*24*time.Hour)

	u := newDashUsageReader(root).read(usageReaderNow)

	if u.Skipped != 1 {
		t.Errorf("skipped = %d, want only the unreadable file inside the window: %+v", u.Skipped, u)
	}
	if len(u.TopBeads) != 1 || u.TopBeads[0].Bead != "gt-fresh" {
		t.Errorf("top beads = %+v, want the one readable record", u.TopBeads)
	}
}

// A poll re-decodes only the files whose mtime moved: the scan rewrites a
// record in place when a run ends, and 1700 files is too many to reopen on
// every minute.
func TestUsageReaderReDecodesOnlyRecordsWhoseMtimeMoved(t *testing.T) {
	t.Parallel()

	root, records := usageTestDir(t)
	path := writeUsageRecord(t, records, "gt-a.work.json",
		usageRecordBody("gt-a", "work", "polecat", usageReaderNow.Add(-time.Hour), 300), time.Hour)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	r := newDashUsageReader(root)
	if u := r.read(usageReaderNow); len(u.TopBeads) != 1 || u.TopBeads[0].Bead != "gt-a" {
		t.Fatalf("the first read gave %+v, want gt-a", u.TopBeads)
	}

	// Rewritten content under the same mtime is served from the cache.
	newBody := usageRecordBody("gt-b", "work", "polecat", usageReaderNow.Add(-time.Hour), 300)
	if err := os.WriteFile(path, []byte(newBody), 0o644); err != nil {
		t.Fatal(err)
	}
	setUsageMtime(t, path, info.ModTime())
	if u := r.read(usageReaderNow); u.TopBeads[0].Bead != "gt-a" {
		t.Errorf("a poll re-read a file whose mtime had not moved: %+v", u.TopBeads)
	}

	// An mtime that moved is a file the scan rewrote, and it is re-decoded.
	setUsageMtime(t, path, info.ModTime().Add(time.Minute))
	if u := r.read(usageReaderNow); u.TopBeads[0].Bead != "gt-b" {
		t.Errorf("a poll served a stale decode for a file that changed: %+v", u.TopBeads)
	}

	// A file the scan removed leaves the cache with it, so the map stays the
	// size of the directory the poll just read.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	r.read(usageReaderNow)
	if _, ok := r.cache[path]; ok {
		t.Error("the cache kept a file the directory no longer holds")
	}
}

// A directory that is not there and a directory with nothing in it are
// different readings: the first is a fault the page names, the second is a town
// that spent nothing.
func TestUsageReaderTellsAnEmptyDayFromAnUnreadableOne(t *testing.T) {
	t.Parallel()

	if u := newDashUsageReader(t.TempDir()).read(usageReaderNow); !u.Unavailable {
		t.Errorf("a missing records directory gave %+v, want unavailable", u)
	}

	root, _ := usageTestDir(t)
	u := newDashUsageReader(root).read(usageReaderNow)
	if u.Unavailable {
		t.Errorf("an empty records directory read as unavailable: %+v", u)
	}
	if len(u.TopBeads) != 0 || u.Skipped != 0 || u.Incomplete != 0 || u.Unmatched != 0 {
		t.Errorf("an empty day is not empty: %+v", u)
	}
	// With no record there is no instant to draw the stamp from.
	if u.AsOf != "" {
		t.Errorf("as of = %q, want empty with no record", u.AsOf)
	}
}

// A usage records directory that is not there is the cluster's absence, and the
// usage pane and the Claude plan pane say so as the reason. A records path that
// is there but cannot be read as a directory is a failed read, so it keeps the
// unavailable mark and no reason.
func TestDashboardUsageAbsentSaysNotInCluster(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	u := newDashUsageReader(root).read(usageReaderNow)
	if !u.Unavailable || u.Reason != dashboard.NotInClusterReason {
		t.Errorf("absent records: %+v, want unavailable with the reason", u)
	}
	plan := newDashboardClaudePlanReader(dashboardClaudePlanPath(root), newDashUsageReader(root), 0).Read(usageReaderNow)
	if !plan.Unavailable || plan.Reason != dashboard.NotInClusterReason {
		t.Errorf("absent series and records: plan %+v, want unavailable with the reason", plan)
	}

	// The records path is a regular file: listing it fails, and the directory is
	// there, so nothing is absent and no reason is named.
	root = t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".runtime", "usage"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".runtime", "usage", usageRecordsSubdir), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	u = newDashUsageReader(root).read(usageReaderNow)
	if !u.Unavailable || u.Reason != "" {
		t.Errorf("unreadable records: %+v, want unavailable and no reason", u)
	}
	plan = newDashboardClaudePlanReader(dashboardClaudePlanPath(root), newDashUsageReader(root), 0).Read(usageReaderNow)
	if !plan.Unavailable || plan.Reason != "" {
		t.Errorf("unreadable records: plan %+v, want unavailable and no reason", plan)
	}
}

// usageRowsCounter counts its reads and answers with the rows built at or after
// since, as the store does; err and fill stand in for a read the reader must not keep.
type usageRowsCounter struct {
	rows   []beads.UsageRecordRow
	err    error
	fill   bool
	sinces []time.Time
}

func (c *usageRowsCounter) read(ctx context.Context, since time.Time, limit int) ([]beads.UsageRecordRow, error) {
	c.sinces = append(c.sinces, since)
	if err := errors.Join(ctx.Err(), c.err); err != nil {
		return nil, err
	}
	if c.fill {
		return make([]beads.UsageRecordRow, limit), nil
	}
	var out []beads.UsageRecordRow
	for _, row := range c.rows {
		if !row.BuiltAt.Before(since) {
			out = append(out, row)
		}
	}
	return out, nil
}

// The panel and the plan's month share one row read: a narrower since inside
// usageRowsKeepFor is answered from it; a wider one, or a failed read, is not.
func TestUsageRowsAreSharedAcrossReaders(t *testing.T) {
	t.Parallel()

	now := usageReaderNow
	panelSince := now.Add(-usageStaleRecord)
	monthSince := now.Add(-usageMonthRecord)
	rows := []beads.UsageRecordRow{
		usageRowFor("gt-recent", dashboard.UsageKindWork, now.Add(-time.Hour), 300),
		usageRowFor("gt-older", dashboard.UsageKindWork, now.Add(-20*24*time.Hour), 600),
	}

	t.Run("a narrower read is answered from the kept read, a wider one reads again", func(t *testing.T) {
		t.Parallel()

		c := &usageRowsCounter{rows: rows}
		r := newDashUsageReader(t.TempDir()).withRows(c.read)

		r.rowRecords(monthSince, now)
		got, reason := r.rowRecords(panelSince, now.Add(10*time.Second))
		if reason != "" {
			t.Errorf("the panel after the month gave reason %q, want none", reason)
		}
		if len(got) != 1 || got[0].Bead != "gt-recent" {
			t.Errorf("the panel after the month = %+v, want only gt-recent", got)
		}
		if len(c.sinces) != 1 {
			t.Errorf("the panel after the month made %d row calls, want 1: the kept read answers it", len(c.sinces))
		}
		if _, reason := r.rowRecords(panelSince, now.Add(usageRowsKeepFor)); reason != "" {
			t.Errorf("a read %v after the kept one gave reason %q, want none", usageRowsKeepFor, reason)
		}
		if len(c.sinces) != 2 {
			t.Errorf("a read %v after the kept one made %d row calls in total, want 2", usageRowsKeepFor, len(c.sinces))
		}
		if got, _ := r.rowRecords(monthSince, now.Add(usageRowsKeepFor)); len(got) != 2 {
			t.Errorf("a wider since gave %d records, want both", len(got))
		}
		if len(c.sinces) != 3 {
			t.Errorf("a wider since made %d row calls in total, want 3", len(c.sinces))
		}
	})

	t.Run("a read whose clock is before the kept one reads again", func(t *testing.T) {
		t.Parallel()

		c := &usageRowsCounter{rows: rows}
		r := newDashUsageReader(t.TempDir()).withRows(c.read)

		r.rowRecords(panelSince, now)
		r.rowRecords(panelSince, now.Add(-time.Second))
		if len(c.sinces) != 2 {
			t.Errorf("a read 1s before the kept one made %d row calls in total, want 2", len(c.sinces))
		}
	})

	t.Run("a failed read leaves the kept read in place", func(t *testing.T) {
		t.Parallel()

		c := &usageRowsCounter{rows: rows}
		r := newDashUsageReader(t.TempDir()).withRows(c.read)

		r.rowRecords(panelSince, now)
		c.err = errors.New("bd is down")
		if _, reason := r.rowRecords(monthSince, now.Add(10*time.Second)); reason != usageRowsReadReason {
			t.Errorf("the wider read after the kept one gave reason %q, want %q", reason, usageRowsReadReason)
		}
		c.err = nil
		got, reason := r.rowRecords(panelSince, now.Add(20*time.Second))
		if reason != "" {
			t.Errorf("the narrower read after the failed one gave reason %q, want none", reason)
		}
		if len(got) != 1 || got[0].Bead != "gt-recent" {
			t.Errorf("the narrower read after the failed one = %+v, want gt-recent from the kept read", got)
		}
		if len(c.sinces) != 2 {
			t.Errorf("row calls = %d, want 2: the failed read, and the kept read answers the last", len(c.sinces))
		}
	})

	for _, tc := range []struct {
		name    string
		c       *usageRowsCounter
		timeout time.Duration
		reason  string
	}{
		{"a failed read", &usageRowsCounter{err: errors.New("bd is down"), rows: rows}, usageRowsTimeout, usageRowsReadReason},
		{"a capped read", &usageRowsCounter{fill: true, rows: rows}, usageRowsTimeout, usageRowsCapReason},
		{"a timed out read", &usageRowsCounter{rows: rows}, 0, usageRowsTimedOutReason},
	} {
		t.Run(tc.name+" is not kept", func(t *testing.T) {
			t.Parallel()

			r := newDashUsageReader(t.TempDir()).withRows(tc.c.read)
			r.rowsTimeout = tc.timeout
			got, reason := r.rowRecords(panelSince, now)
			if reason != tc.reason {
				t.Fatalf("the failing read gave reason %q, want %q", reason, tc.reason)
			}
			if got != nil {
				t.Fatalf("the failing read gave %+v records, want none", got)
			}

			tc.c.err, tc.c.fill = nil, false
			r.rowsTimeout = usageRowsTimeout
			got, reason = r.rowRecords(panelSince, now.Add(time.Second))
			if reason != "" {
				t.Errorf("the read after it gave reason %q, want none", reason)
			}
			if len(got) != 1 || got[0].Bead != "gt-recent" {
				t.Errorf("the read after it = %+v, want gt-recent read again", got)
			}
			if len(tc.c.sinces) != 2 {
				t.Errorf("the read after it made %d row calls in total, want 2", len(tc.c.sinces))
			}
		})
	}
}
