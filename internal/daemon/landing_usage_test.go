package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steveyegge/gastown/internal/agentlog"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/workspaceid"
)

// omUsageOnDisk is the record file the real writer keeps for a bead's om run:
// the usage record plus the ids of the sessions it counted.
type omUsageOnDisk struct {
	dashboard.UsageRecord
	Sessions []string `json:"sessions"`
	Error    string   `json:"error"`
}

func readOMUsage(t *testing.T, town, bead string) omUsageOnDisk {
	t.Helper()
	path := filepath.Join(constants.TownRuntimePath(town), "usage", "beads", bead+".om.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rec omUsageOnDisk
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// fixedList is the transcript lister a test gives the sink: whatever the review
// directory, these are the files its project directories hold.
func fixedList(paths ...string) func(context.Context, string, string) ([]string, error) {
	return func(context.Context, string, string) ([]string, error) { return paths, nil }
}

// failingUsageStore is a usage_records store whose write always fails, for the
// half-written case: the record file is written and the row is not.
type failingUsageStore struct{ err error }

func (s failingUsageStore) WriteUsageRecord(context.Context, beads.UsageRecordRow) error {
	return s.err
}

// TestLandingUsageSinkWiresTheUsageRecordStore: the sink a rig's landing worker
// records om usage through carries the town's usage_records store, so a
// review's record is filed as a row beside its file and never as a file alone.
func TestLandingUsageSinkWiresTheUsageRecordStore(t *testing.T) {
	t.Parallel()
	store := beadsfake.New()
	d := &Daemon{
		config:           &Config{TownRoot: t.TempDir()},
		logger:           log.New(io.Discard, "", 0),
		openUsageRecords: func() usageRecordStore { return store },
	}
	if got := d.omUsageSinkFor(t.TempDir()).store; got != store {
		t.Errorf("the landing worker's usage_records store = %v, want the daemon's store %v", got, store)
	}
}

// TestLandingUsageFileFailureWritesNoRow: a record the usage tree cannot take
// costs the row too. The file is written first and refuses the record, so a
// refused record never reaches the rows, and the review logs the record as not
// written rather than as no usage.
func TestLandingUsageFileFailureWritesNoRow(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	// A file where the usage tree's directory goes: the record file cannot be
	// created under it.
	if err := os.MkdirAll(constants.TownRuntimePath(town), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(constants.TownRuntimePath(town), "usage"), []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	proj := t.TempDir()
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	transcript := filepath.Join(proj, "run.jsonl")
	writeUsageTranscript(t, transcript, start.Add(time.Minute), seatCallLine("run", 100, 0, 20))
	store := beadsfake.New()
	var logged []string
	sink := &omUsageSink{townRoot: town, store: store, list: fixedList(transcript),
		logf: func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }}

	sink.record(context.Background(), land.ReviewUsage{BeadID: "gt-abc", Rig: "gastown", Dir: proj,
		Start: start, End: start.Add(time.Hour)})

	rows, err := store.ReadUsageRecords(context.Background(), time.Time{}, 0)
	if err != nil {
		t.Fatalf("reading the usage records: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("usage rows = %d, want none: the record the file refused must not reach the rows", len(rows))
	}
	if n := loggedLinesWith(logged, "its record file is not written"); n != 1 {
		t.Errorf("file failure logged %d times, want once: %q", n, logged)
	}
}

// TestLandingUsageWritesTheRowAndTheFile: an om review's usage is filed in one
// write as the town's usage_records row and as the record file, and the row
// carries the same record as the file.
func TestLandingUsageWritesTheRowAndTheFile(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	proj := t.TempDir()
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	transcript := filepath.Join(proj, "run.jsonl")
	writeUsageTranscript(t, transcript, start.Add(time.Minute), seatCallLine("run", 100, 0, 20))
	store := beadsfake.New()
	sink := &omUsageSink{townRoot: town, store: store, list: fixedList(transcript), logf: func(string, ...any) {}}

	sink.record(context.Background(), land.ReviewUsage{BeadID: "gt-abc", Rig: "gastown", Dir: proj,
		Start: start, End: end})

	rows, err := store.ReadUsageRecords(context.Background(), time.Time{}, 0)
	if err != nil {
		t.Fatalf("reading the usage records: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("usage rows = %d, want one for the review's run", len(rows))
	}
	row := rows[0]
	if row.Record.Bead != "gt-abc" || row.Record.Kind != dashboard.UsageKindOM || row.Record.Class != dashboard.UsageClassOMReview {
		t.Errorf("row names bead %q kind %q class %q, want gt-abc %q %q",
			row.Record.Bead, row.Record.Kind, row.Record.Class, dashboard.UsageKindOM, dashboard.UsageClassOMReview)
	}
	if !row.BuiltAt.Equal(end) {
		t.Errorf("row built at %v, want the run's end %v", row.BuiltAt, end)
	}
	if got := strings.Join(row.Sessions, ","); got != "run" {
		t.Errorf("row sessions = %q, want the review's own session", got)
	}

	file := readOMUsage(t, town, "gt-abc")
	if !file.UsageRecord.Start.Equal(row.Record.Start) || !file.End.Equal(row.Record.End) {
		t.Errorf("file bounds %v..%v, want the row's %v..%v", file.Start, file.End, row.Record.Start, row.Record.End)
	}
	if file.Totals != row.Record.Totals {
		t.Errorf("file totals %+v, want the row's %+v", file.Totals, row.Record.Totals)
	}
	if got := strings.Join(file.Sessions, ","); got != "run" {
		t.Errorf("file sessions = %q, want the review's own session", got)
	}
}

// TestLandingUsageRowFailureKeepsTheFile: a row that cannot be written costs the
// row and not the record: the file is still written, and the failure is logged
// rather than read as a review with no usage.
func TestLandingUsageRowFailureKeepsTheFile(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	proj := t.TempDir()
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	transcript := filepath.Join(proj, "run.jsonl")
	writeUsageTranscript(t, transcript, start.Add(time.Minute), seatCallLine("run", 100, 0, 20))
	var logged []string
	sink := &omUsageSink{townRoot: town,
		store: failingUsageStore{err: errors.New("bd sample add: Dolt is down")},
		list:  fixedList(transcript),
		logf:  func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }}

	sink.record(context.Background(), land.ReviewUsage{BeadID: "gt-abc", Rig: "gastown", Dir: proj,
		Start: start, End: start.Add(time.Hour)})

	file := readOMUsage(t, town, "gt-abc")
	if got := strings.Join(file.Sessions, ","); got != "run" {
		t.Errorf("file sessions = %q, want the review's session written beside the failed row", got)
	}
	if n := loggedLinesWith(logged, "its usage_records row is not written"); n != 1 {
		t.Errorf("row failure logged %d times, want once: %q", n, logged)
	}
	if n := loggedLinesWith(logged, "Dolt is down"); n != 1 {
		t.Errorf("row failure does not name its cause: %q", logged)
	}
}

// TestLandingUsageSumsTranscriptsOfTheRun: a review's record sums the transcripts
// its run wrote and leaves out an earlier run's, carries the bead and rig with
// kind om, and a second review adds its own session to the same record.
func TestLandingUsageSumsTranscriptsOfTheRun(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	proj := t.TempDir()
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	old := filepath.Join(proj, "old.jsonl")
	writeUsageTranscript(t, old, start.Add(-time.Hour), seatCallLine("old", 900, 0, 900))
	first := filepath.Join(proj, "first.jsonl")
	writeUsageTranscript(t, first, start.Add(30*time.Minute), seatCallLine("first", 100, 10, 20))
	second := filepath.Join(proj, "second.jsonl")
	writeUsageTranscript(t, second, start.Add(time.Hour), seatCallLine("second", 200, 0, 30))
	sink := &omUsageSink{townRoot: town, store: beadsfake.New(), list: fixedList(old, first, second), logf: func(string, ...any) {}}

	sink.record(context.Background(), land.ReviewUsage{BeadID: "gt-abc", Rig: "gastown", Dir: proj,
		Start: start, End: start.Add(2 * time.Hour)})

	rec := readOMUsage(t, town, "gt-abc")
	if rec.Kind != dashboard.UsageKindOM || rec.Class != dashboard.UsageClassOMReview {
		t.Errorf("record kind %q class %q, want %q %q", rec.Kind, rec.Class, dashboard.UsageKindOM, dashboard.UsageClassOMReview)
	}
	if rec.Bead != "gt-abc" || rec.Rig != "gastown" {
		t.Errorf("record bead %q rig %q, want gt-abc gastown", rec.Bead, rec.Rig)
	}
	if got := strings.Join(rec.Sessions, ","); got != "first,second" {
		t.Errorf("counted sessions = %q, want the two written since the start (first,second)", got)
	}
	if rec.Totals.Calls != 2 || rec.Totals.Output != 50 {
		t.Errorf("totals calls %d output %d, want 2 and 50 from the two transcripts", rec.Totals.Calls, rec.Totals.Output)
	}

	// A second review of the same bead starts after the first one's transcripts
	// were last written, so it counts its own session and not theirs.
	secondStart := start.Add(90 * time.Minute)
	third := filepath.Join(proj, "third.jsonl")
	writeUsageTranscript(t, third, secondStart.Add(30*time.Minute), seatCallLine("third", 300, 0, 7))
	sink.list = fixedList(old, first, second, third)
	sink.record(context.Background(), land.ReviewUsage{BeadID: "gt-abc", Rig: "gastown", Dir: proj,
		Start: secondStart, End: secondStart.Add(2 * time.Hour)})

	rec = readOMUsage(t, town, "gt-abc")
	if got := strings.Join(rec.Sessions, ","); got != "first,second,third" {
		t.Errorf("after the second review counted sessions = %q, want first,second,third", got)
	}
	if rec.Totals.Calls != 3 || rec.Totals.Output != 57 {
		t.Errorf("after the second review calls %d output %d, want 3 and 57", rec.Totals.Calls, rec.Totals.Output)
	}
}

// TestLandingUsageNoTranscriptWritesNothing: a review that wrote no transcript
// writes no record and says so once for its bead. A write or read that fails is
// logged and dropped, so the landing never sees it.
func TestLandingUsageNoTranscriptWritesNothing(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	window := land.ReviewUsage{BeadID: "gt-abc", Rig: "gastown", Dir: t.TempDir(), Start: start, End: start.Add(time.Hour)}

	t.Run("no transcript writes nothing and logs once across two reviews", func(t *testing.T) {
		town := t.TempDir()
		var logged []string
		writes := 0
		sink := &omUsageSink{townRoot: town, list: fixedList(), logf: func(f string, a ...any) {
			logged = append(logged, fmt.Sprintf(f, a...))
		}, write: func(string, dashboard.UsageRecord, []string) error {
			writes++
			return nil
		}}
		sink.record(context.Background(), window)
		sink.record(context.Background(), window)
		if writes != 0 {
			t.Errorf("writes = %d, want none for a review with no transcript", writes)
		}
		if n := loggedLinesWith(logged, "wrote no transcript"); n != 1 {
			t.Errorf("no-transcript note logged %d times across two reviews, want once: %q", n, logged)
		}
	})

	t.Run("a failing write is logged and does not fail the review", func(t *testing.T) {
		proj := t.TempDir()
		transcript := filepath.Join(proj, "run.jsonl")
		writeUsageTranscript(t, transcript, start.Add(time.Minute), seatCallLine("run", 10, 0, 1))
		var logged []string
		sink := &omUsageSink{townRoot: t.TempDir(), list: fixedList(transcript), logf: func(f string, a ...any) {
			logged = append(logged, fmt.Sprintf(f, a...))
		}, write: func(string, dashboard.UsageRecord, []string) error {
			return errors.New("disk full")
		}}
		sink.record(context.Background(), window)
		if n := loggedLinesWith(logged, "disk full"); n != 1 {
			t.Errorf("the write failure logged %d times, want once: %q", n, logged)
		}
	})

	t.Run("an unreadable workspace map writes nothing and is logged", func(t *testing.T) {
		town := t.TempDir()
		mapPath := filepath.Join(town, workspaceid.File)
		if err := os.MkdirAll(filepath.Dir(mapPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(mapPath, []byte("{not json"), 0o644); err != nil {
			t.Fatal(err)
		}
		proj := t.TempDir()
		transcript := filepath.Join(proj, "run.jsonl")
		writeUsageTranscript(t, transcript, start.Add(time.Minute), seatCallLine("run", 10, 0, 1))
		var logged []string
		writes := 0
		sink := &omUsageSink{townRoot: town, list: fixedList(transcript), logf: func(f string, a ...any) {
			logged = append(logged, fmt.Sprintf(f, a...))
		}, write: func(string, dashboard.UsageRecord, []string) error {
			writes++
			return nil
		}}
		sink.record(context.Background(), window)
		if writes != 0 || loggedLinesWith(logged, "not written") != 1 {
			t.Errorf("writes = %d, logged %q; want no write and the refusal logged once", writes, logged)
		}
	})
}

// TestLandingUsageUnparseableTranscriptIsLoggedAndMarked: a transcript with a
// line that does not parse is still counted, its record is marked incomplete,
// and the read error is logged, not returned to the landing.
func TestLandingUsageUnparseableTranscriptIsLoggedAndMarked(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	proj := t.TempDir()
	transcript := filepath.Join(proj, "run.jsonl")
	writeUsageTranscript(t, transcript, start.Add(time.Minute), seatCallLine("run", 10, 0, 1)+"not json\n")
	var logged []string
	var got dashboard.UsageRecord
	writes := 0
	sink := &omUsageSink{townRoot: t.TempDir(), list: fixedList(transcript), logf: func(f string, a ...any) {
		logged = append(logged, fmt.Sprintf(f, a...))
	}, write: func(_ string, rec dashboard.UsageRecord, _ []string) error {
		writes++
		got = rec
		return nil
	}}
	sink.record(context.Background(), land.ReviewUsage{BeadID: "gt-abc", Rig: "gastown", Dir: proj,
		Start: start, End: start.Add(time.Hour)})
	if writes != 1 {
		t.Fatalf("writes = %d, want the record written with its readable calls", writes)
	}
	if got.Complete {
		t.Errorf("record is complete, want incomplete: a transcript line did not parse")
	}
	if got.Totals.Calls != 1 {
		t.Errorf("calls = %d, want the one readable call counted", got.Totals.Calls)
	}
	if n := loggedLinesWith(logged, "do not parse"); n != 1 {
		t.Errorf("parse error logged %d times, want once: %q", n, logged)
	}
}

// TestLandingUsageHonoursEndBound: of four transcripts, the record sums the two
// last written inside the review's window. One written before the start is an
// earlier run's and one written after the end is the next round's; both are
// left out. A transcript written exactly at the end counts. A second review
// adds its own session to the same record, and the late transcript stays out.
func TestLandingUsageHonoursEndBound(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	proj := t.TempDir()
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	before := filepath.Join(proj, "before.jsonl")
	writeUsageTranscript(t, before, start.Add(-time.Minute), seatCallLine("before", 900, 0, 900))
	inA := filepath.Join(proj, "in-a.jsonl")
	writeUsageTranscript(t, inA, start.Add(10*time.Minute), seatCallLine("in-a", 100, 0, 10))
	inB := filepath.Join(proj, "in-b.jsonl")
	writeUsageTranscript(t, inB, end, seatCallLine("in-b", 200, 0, 20))
	late := filepath.Join(proj, "late.jsonl")
	writeUsageTranscript(t, late, end.Add(time.Second), seatCallLine("late", 5000, 0, 5000))
	sink := &omUsageSink{townRoot: town, store: beadsfake.New(), list: fixedList(before, inA, inB, late), logf: func(string, ...any) {}}

	sink.record(context.Background(), land.ReviewUsage{BeadID: "gt-abc", Rig: "gastown", Dir: proj,
		Start: start, End: end})

	rec := readOMUsage(t, town, "gt-abc")
	if got := strings.Join(rec.Sessions, ","); got != "in-a,in-b" {
		t.Errorf("counted sessions = %q, want only the two inside the window (in-a,in-b)", got)
	}
	if rec.Totals.Calls != 2 || rec.Totals.Input != 300 || rec.Totals.Output != 30 {
		t.Errorf("totals calls %d input %d output %d, want 2, 300 and 30", rec.Totals.Calls, rec.Totals.Input, rec.Totals.Output)
	}
	if !rec.Complete {
		t.Errorf("record is incomplete, want complete: both transcripts were read whole")
	}

	// The second review opens after the late transcript was written, so that
	// transcript is still the next round's and is excluded from it too.
	secondStart := end.Add(time.Minute)
	third := filepath.Join(proj, "third.jsonl")
	writeUsageTranscript(t, third, secondStart.Add(30*time.Minute), seatCallLine("third", 300, 0, 7))
	sink.list = fixedList(before, inA, inB, late, third)
	sink.record(context.Background(), land.ReviewUsage{BeadID: "gt-abc", Rig: "gastown", Dir: proj,
		Start: secondStart, End: secondStart.Add(2 * time.Hour)})

	rec = readOMUsage(t, town, "gt-abc")
	if got := strings.Join(rec.Sessions, ","); got != "in-a,in-b,third" {
		t.Errorf("after the second review counted sessions = %q, want in-a,in-b,third", got)
	}
	if rec.Totals.Calls != 3 || rec.Totals.Output != 37 {
		t.Errorf("after the second review calls %d output %d, want 3 and 37", rec.Totals.Calls, rec.Totals.Output)
	}
}

// TestLandingUsageUnreadableDirWritesIncompleteRecord: an unreadable review
// directory still leaves a record file. It is incomplete, names the error's first
// line in its error field, and counts no session. The error is logged with its
// path, on a line that is not the no-transcript note.
func TestLandingUsageUnreadableDirWritesIncompleteRecord(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	window := land.ReviewUsage{BeadID: "gt-abc", Rig: "gastown", Dir: t.TempDir(), Start: start, End: start.Add(time.Hour)}
	town := t.TempDir()
	var logged []string
	sink := &omUsageSink{townRoot: town, list: func(context.Context, string, string) ([]string, error) {
		return nil, errors.New("reading Claude project directory /x/projects/h: permission denied\nsecond line")
	}, logf: func(f string, a ...any) {
		logged = append(logged, fmt.Sprintf(f, a...))
	}}

	sink.record(context.Background(), window)

	rec := readOMUsage(t, town, "gt-abc")
	if rec.Complete {
		t.Errorf("record is complete, want incomplete: its review directory could not be read")
	}
	if want := "reading Claude project directory /x/projects/h: permission denied"; rec.Error != want {
		t.Errorf("record error = %q, want the error's first line %q", rec.Error, want)
	}
	if len(rec.Sessions) != 0 || rec.Totals.Calls != 0 {
		t.Errorf("record counts %d sessions and %d calls, want none", len(rec.Sessions), rec.Totals.Calls)
	}
	if n := loggedLinesWith(logged, "/x/projects/h: permission denied"); n != 1 {
		t.Errorf("listing error logged %d times, want once with its path: %q", n, logged)
	}
	if n := loggedLinesWith(logged, "wrote no transcript"); n != 0 {
		t.Errorf("unreadable directory logged as no transcript: %q", logged)
	}
}

// TestLandingUsageStalledReadIsBounded: a read that blocks until its context ends
// is cut at the bound. The record is incomplete with the timeout as its reason,
// and the timeout is logged once. The bound has already passed, so nothing waits.
func TestLandingUsageStalledReadIsBounded(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	town := t.TempDir()
	var logged []string
	sink := &omUsageSink{townRoot: town, list: func(ctx context.Context, _, _ string) ([]string, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}, bound: func(ctx context.Context) (context.Context, context.CancelFunc) {
		return context.WithDeadline(ctx, time.Unix(0, 0))
	}, logf: func(f string, a ...any) {
		logged = append(logged, fmt.Sprintf(f, a...))
	}}

	sink.record(context.Background(), land.ReviewUsage{BeadID: "gt-abc", Rig: "gastown", Dir: t.TempDir(),
		Start: start, End: start.Add(time.Hour)})

	rec := readOMUsage(t, town, "gt-abc")
	if rec.Complete || rec.Error != "transcript read timed out" {
		t.Errorf("record complete %v error %q, want incomplete with the timeout as its error", rec.Complete, rec.Error)
	}
	if n := loggedLinesWith(logged, "transcript read timed out"); n != 1 {
		t.Errorf("timeout logged %d times, want once: %q", n, logged)
	}
}

// TestLandingUsageUnreadableFileKeepsReadableSum: a transcript that cannot be read
// is logged with its path and marks the record incomplete, while the readable
// transcripts are still counted.
func TestLandingUsageUnreadableFileKeepsReadableSum(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	window := land.ReviewUsage{BeadID: "gt-abc", Rig: "gastown", Dir: t.TempDir(), Start: start, End: start.Add(time.Hour)}

	t.Run("unreadable transcript is logged with its path and marks the record incomplete", func(t *testing.T) {
		t.Parallel()
		proj := t.TempDir()
		good := filepath.Join(proj, "good.jsonl")
		writeUsageTranscript(t, good, start.Add(time.Minute), seatCallLine("good", 10, 0, 1))
		gone := filepath.Join(proj, "gone.jsonl")
		var logged []string
		var got dashboard.UsageRecord
		writes := 0
		sink := &omUsageSink{townRoot: t.TempDir(), list: fixedList(good, gone), logf: func(f string, a ...any) {
			logged = append(logged, fmt.Sprintf(f, a...))
		}, write: func(_ string, rec dashboard.UsageRecord, _ []string) error {
			writes++
			got = rec
			return nil
		}}
		sink.record(context.Background(), window)
		if writes != 1 {
			t.Fatalf("writes = %d, want the record of the readable transcript", writes)
		}
		if got.Complete {
			t.Errorf("record is complete, want incomplete: a transcript could not be read")
		}
		if n := loggedLinesWith(logged, gone); n != 1 {
			t.Errorf("unreadable transcript logged %d times with its path, want once: %q", n, logged)
		}
		if n := loggedLinesWith(logged, "wrote no transcript"); n != 0 {
			t.Errorf("unreadable transcript logged as no transcript: %q", logged)
		}
	})

	t.Run("only unreadable transcripts mark the record incomplete", func(t *testing.T) {
		t.Parallel()
		var got dashboard.UsageRecord
		writes := 0
		sink := &omUsageSink{townRoot: t.TempDir(), list: fixedList(filepath.Join(t.TempDir(), "gone.jsonl")),
			logf: func(string, ...any) {}, write: func(_ string, rec dashboard.UsageRecord, _ []string) error {
				writes++
				got = rec
				return nil
			}}
		sink.record(context.Background(), window)
		if writes != 1 || got.Complete {
			t.Errorf("writes = %d complete = %v, want one incomplete record for the transcript that could not be read", writes, got.Complete)
		}
	})
}

// TestLandingUsageReadErrorIsSurfaced: a transcript with no session id is logged
// as a read error, never as a review that wrote no transcript, and writes nothing.
func TestLandingUsageReadErrorIsSurfaced(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	window := land.ReviewUsage{BeadID: "gt-abc", Rig: "gastown", Dir: t.TempDir(), Start: start, End: start.Add(time.Hour)}

	t.Run("a transcript with no session id writes nothing and says so", func(t *testing.T) {
		t.Parallel()
		var logged []string
		writes := 0
		sink := &omUsageSink{townRoot: t.TempDir(), list: fixedList(filepath.Join(t.TempDir(), ".jsonl")),
			logf: func(f string, a ...any) {
				logged = append(logged, fmt.Sprintf(f, a...))
			}, write: func(string, dashboard.UsageRecord, []string) error {
				writes++
				return nil
			}}
		sink.record(context.Background(), window)
		if writes != 0 {
			t.Errorf("writes = %d, want none: no session could be read", writes)
		}
		if n := loggedLinesWith(logged, "none of its review transcripts could be read"); n != 1 {
			t.Errorf("no-readable-transcript note logged %d times, want once: %q", n, logged)
		}
		if n := loggedLinesWith(logged, "wrote no transcript"); n != 0 {
			t.Errorf("logged as no transcript: %q", logged)
		}
	})
}

// TestLandingUsageRealLayout: with the production lister and no fake, a review
// directory's transcripts are found in the Claude project directory its run
// wrote them to, and the record is the sum of the ones inside the window.
func TestLandingUsageRealLayout(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	reviewDir := filepath.Join(town, "gastown", "review", "gt-abc")
	if err := os.MkdirAll(reviewDir, 0o755); err != nil {
		t.Fatal(err)
	}
	projDir, err := agentlog.ClaudeProjectDirIn(filepath.Join(town, ".claude-town"), reviewDir)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	writeUsageTranscript(t, filepath.Join(projDir, "run-a.jsonl"), start.Add(5*time.Minute), seatCallLine("run-a", 100, 0, 10))
	writeUsageTranscript(t, filepath.Join(projDir, "run-b.jsonl"), start.Add(20*time.Minute), seatCallLine("run-b", 200, 50, 20))
	writeUsageTranscript(t, filepath.Join(projDir, "earlier.jsonl"), start.Add(-time.Hour), seatCallLine("earlier", 9000, 0, 9000))
	writeUsageTranscript(t, filepath.Join(projDir, "later.jsonl"), end.Add(time.Hour), seatCallLine("later", 9000, 0, 9000))
	// The Claude config dir and home are the test's own, so the production lister
	// reads nothing of the host's environment.
	configDir := t.TempDir()
	home := t.TempDir()
	var logged []string
	sink := &omUsageSink{townRoot: town, store: beadsfake.New(),
		configDirFor: func() (string, error) { return configDir, nil },
		userHomeDir:  func() (string, error) { return home, nil },
		logf: func(f string, a ...any) {
			logged = append(logged, fmt.Sprintf(f, a...))
		}}

	sink.record(context.Background(), land.ReviewUsage{BeadID: "gt-abc", Rig: "gastown", Dir: reviewDir,
		Start: start, End: end})

	if len(logged) != 0 {
		t.Errorf("logged %q, want nothing for a clean run", logged)
	}
	rec := readOMUsage(t, town, "gt-abc")
	if got := strings.Join(rec.Sessions, ","); got != "run-a,run-b" {
		t.Errorf("counted sessions = %q, want run-a,run-b", got)
	}
	if rec.Totals.Calls != 2 || rec.Totals.Input != 300 || rec.Totals.CacheRead != 50 || rec.Totals.Output != 30 {
		t.Errorf("totals calls %d input %d cache read %d output %d, want 2, 300, 50 and 30",
			rec.Totals.Calls, rec.Totals.Input, rec.Totals.CacheRead, rec.Totals.Output)
	}
	if !rec.Complete {
		t.Errorf("record is incomplete, want complete")
	}
}

// TestLandingUsagePodOMLayout: in the daemon pod om's claude child runs with
// CLAUDE_CONFIG_DIR unset (internal/land/review.go omUnsetEnv, applied at the
// review run) and HOME the container's (/root), so its transcript is written
// under the Claude config dir's projects subdirectory, whose name Claude Code
// derives from the review directory (Claude Code's project naming). The test
// drives that shape: the lister resolves its config dir through the production
// resolution with CLAUDE_CONFIG_DIR unset and HOME injected, and the transcript
// sits at the literal projects path under HOME rather than at the resolver's
// answer, so a resolver that errors or is removed leaves the transcript
// unreached. A review whose transcript sits exactly there writes its usage
// record; a review with no transcript writes nothing and keeps the one reason
// line (gt-xxhzf6).
func TestLandingUsagePodOMLayout(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	home := t.TempDir()
	reviewDir := filepath.Join(town, "gastown", "review", "gt-abc")
	// The transcript's path is the documented shape written literally, not the
	// resolver's answer, so the assertion below does not move with the code it
	// drives.
	projDir, err := agentlog.ClaudeProjectDirIn(filepath.Join(home, ".claude"), reviewDir)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	writeUsageTranscript(t, filepath.Join(projDir, "session.jsonl"), start.Add(10*time.Minute), seatCallLine("session", 120, 0, 12))
	var logged []string
	sink := &omUsageSink{townRoot: town, store: beadsfake.New(),
		// CLAUDE_CONFIG_DIR unset (getenv returns "") and HOME the injected
		// container home: the production resolution must yield $HOME/.claude.
		configDirFor: func() (string, error) {
			return config.ClaudeConfigDirFrom(func(string) string { return "" },
				func() (string, error) { return home, nil })
		},
		userHomeDir: func() (string, error) { return home, nil },
		logf: func(f string, a ...any) {
			logged = append(logged, fmt.Sprintf(f, a...))
		}}

	sink.record(context.Background(), land.ReviewUsage{BeadID: "gt-abc", Rig: "gastown", Dir: reviewDir,
		Start: start, End: end})

	rec := readOMUsage(t, town, "gt-abc")
	if len(rec.Sessions) != 1 || rec.Sessions[0] != "session" || rec.Totals.Calls != 1 {
		t.Errorf("record sessions = %v calls = %d, want the review's own session written at $HOME/.claude/projects", rec.Sessions, rec.Totals.Calls)
	}

	// A review that wrote no transcript still writes no record and says so once.
	quietDir := filepath.Join(town, "gastown", "review", "gt-def")
	sink.record(context.Background(), land.ReviewUsage{BeadID: "gt-def", Rig: "gastown", Dir: quietDir,
		Start: start, End: end})
	if _, err := os.Stat(filepath.Join(constants.TownRuntimePath(town), "usage", "beads", "gt-def.om.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a review with no transcript wrote a record (stat err %v), want none", err)
	}
	if n := loggedLinesWith(logged, "wrote no transcript"); n != 1 {
		t.Errorf("no-transcript note logged %d times, want once: %q", n, logged)
	}
}

// TestLandingUsageRefusesUnsafeBeadID: a bead id that could name a file outside
// the usage directory, or is not a plain id, is refused with a logged error
// before any transcript is listed, and no file is written. A plain id writes
// its record.
func TestLandingUsageRefusesUnsafeBeadID(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	for _, id := range []string{"", "..", "../escape", "a/b", `a\b`, "gt..x", "gt abc", "gt:abc", "gt\x00"} {
		t.Run(fmt.Sprintf("%q", id), func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			listed := 0
			var logged []string
			sink := &omUsageSink{townRoot: town, list: func(context.Context, string, string) ([]string, error) {
				listed++
				return []string{filepath.Join(t.TempDir(), "run.jsonl")}, nil
			}, logf: func(f string, a ...any) {
				logged = append(logged, fmt.Sprintf(f, a...))
			}}

			sink.record(context.Background(), land.ReviewUsage{BeadID: id, Rig: "gastown", Dir: t.TempDir(),
				Start: start, End: start.Add(time.Hour)})

			if listed != 0 {
				t.Errorf("transcripts listed %d times for an unsafe id, want none", listed)
			}
			if n := loggedLinesWith(logged, "not a plain id"); n != 1 {
				t.Errorf("refusal logged %d times, want once: %q", n, logged)
			}
			if _, err := os.Stat(filepath.Join(constants.TownRuntimePath(town), "usage")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("usage directory exists (stat err %v), want no file written for an unsafe id", err)
			}
		})
	}
	t.Run("a plain id writes its record", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		proj := t.TempDir()
		writeUsageTranscript(t, filepath.Join(proj, "run.jsonl"), start.Add(time.Minute), seatCallLine("run", 10, 0, 1))
		sink := &omUsageSink{townRoot: town, store: beadsfake.New(), list: fixedList(filepath.Join(proj, "run.jsonl")), logf: func(string, ...any) {}}

		sink.record(context.Background(), land.ReviewUsage{BeadID: "gt-6qc3nw.13", Rig: "gastown", Dir: proj,
			Start: start, End: start.Add(time.Hour)})

		if rec := readOMUsage(t, town, "gt-6qc3nw.13"); rec.Totals.Calls != 1 {
			t.Errorf("record calls = %d, want 1", rec.Totals.Calls)
		}
	})
}

// A panic in the transcript read goes to onPanic, and the caller gets the read's error at once (gt-e7s1yj).
func TestPatrolGuardLandingUsageAnswersAPanic(t *testing.T) {
	t.Parallel()
	var panics []any
	synctest.Test(t, func(t *testing.T) {
		sink := &omUsageSink{townRoot: t.TempDir(), logf: func(string, ...any) {}}
		sink.onPanic = func(r any) { panics = append(panics, r) }
		sink.list = func(context.Context, string, string) ([]string, error) { panic("read boom") }

		_, err := sink.readRun(context.Background(), land.ReviewUsage{BeadID: "gt-abc", Rig: "gastown", Dir: t.TempDir()})
		if err == nil || errors.Is(err, errReadTimedOut) {
			t.Errorf("readRun error = %v, want the read's error, not a timeout", err)
		}
	})
	// synctest.Test returns only once the read goroutine has exited, so onPanic has run.
	if len(panics) != 1 || panics[0] != "read boom" {
		t.Errorf("onPanic got %v, want once with the panic value", panics)
	}
}

// TestLandingUsageSinkPanicHookIsWired: the sink the daemon builds through
// omUsageSinkFor hands a recovered panic to patrol:landing_usage, so a panic in
// the transcript read is recorded and not dropped (gt-fl6fs9).
func TestLandingUsageSinkPanicHookIsWired(t *testing.T) {
	t.Parallel()
	d := &Daemon{
		config:           &Config{TownRoot: t.TempDir()},
		logger:           log.New(io.Discard, "", 0),
		openUsageRecords: func() usageRecordStore { return beadsfake.New() },
	}
	sink := d.omUsageSinkFor(t.TempDir())
	if sink.onPanic == nil {
		t.Fatal("the landing worker's usage sink has no onPanic hook, so a panic in the transcript read records nothing")
	}
	sink.onPanic("wiring boom")
	if recs := d.heartbeatPanics.since(time.Time{}); len(recs) != 1 || recs[0].step != "patrol:landing_usage" || recs[0].value != "wiring boom" {
		t.Errorf("heartbeat panics = %+v, want one patrol:landing_usage record with the panic value", recs)
	}
}

// loggedLinesWith counts the lines that hold sub.
func loggedLinesWith(lines []string, sub string) int {
	n := 0
	for _, l := range lines {
		if strings.Contains(l, sub) {
			n++
		}
	}
	return n
}
