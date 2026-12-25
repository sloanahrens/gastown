package land

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/jev/battery"
)

var recordAt = time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)

func recordWork(bead, head string) Work {
	return Work{
		BeadID: bead, Rig: "gastown", Branch: "polecat/opal/" + bead, Head: head,
		Target: "main", Worker: "opal", Submitted: recordAt.Add(-time.Minute),
	}
}

func newRecorder(t *testing.T) (*SubmissionRecorder, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), SubmissionsSeenFile)
	return &SubmissionRecorder{Path: path, Now: func() time.Time { return recordAt }}, path
}

func readRecords(t *testing.T, path string) []SubmissionRecord {
	t.Helper()
	recs, err := ReadSubmissionRecords(path)
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

// TestSubmissionRecordHoldsNoCommitText: the record holds no commit text, so the
// first-sight log is the work's own fields and the landing reads no clone for
// it. A field named Subjects or Numstat would put commit text back in the log.
func TestSubmissionRecordHoldsNoCommitText(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeOf(SubmissionRecord{})
	for _, name := range []string{"Subjects", "Numstat"} {
		if _, ok := typ.FieldByName(name); ok {
			t.Errorf("SubmissionRecord has a %s field, want the record without commit text", name)
		}
	}
}

// A line written before the commit fields were dropped still decodes, and its
// subjects and stat are ignored.
func TestSubmissionRecordDecodesALegacyLineWithCommitText(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), SubmissionsSeenFile)
	line := `{"seen_at":"2026-10-21T09:00:00Z","bead":"gt-a","rig":"gastown","branch":"polecat/opal/gt-a","head":"h1","target":"main","subjects":["fix: a"],"numstat":"3\t1\tx.go"}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}

	recs := readRecords(t, path)
	if len(recs) != 1 || recs[0].Bead != "gt-a" || recs[0].Head != "h1" || !recs[0].SeenAt.Equal(recordAt) {
		t.Fatalf("records = %+v, want the legacy line's own fields", recs)
	}
}

// The worker writes one first-sight record per submission it has not recorded,
// and none for one already recorded, at the same bead and head.
func TestSubmissionRecorderWritesOneRecordPerNewSubmission(t *testing.T) {
	t.Parallel()
	rec, path := newRecorder(t)

	wrote, err := rec.Record(recordWork("gt-a", "h1"))
	if err != nil || !wrote {
		t.Fatalf("first sight = %v, %v; want a record written", wrote, err)
	}
	wrote, err = rec.Record(recordWork("gt-a", "h1"))
	if err != nil || wrote {
		t.Fatalf("second sight = %v, %v; want no record for one already recorded", wrote, err)
	}
	if wrote, err = rec.Record(recordWork("gt-a", "h2")); err != nil || !wrote {
		t.Fatalf("new head = %v, %v; want a record for the new head", wrote, err)
	}

	recs := readRecords(t, path)
	if len(recs) != 2 {
		t.Fatalf("log holds %d records, want 2 (one per bead and head)", len(recs))
	}
	got := recs[0]
	if !got.SeenAt.Equal(recordAt) || got.Bead != "gt-a" || got.Rig != "gastown" || got.Branch != "polecat/opal/gt-a" ||
		got.Head != "h1" || got.Target != "main" || !got.Submitted.Equal(recordAt.Add(-time.Minute)) {
		t.Errorf("record = %+v, want the submission's own fields and the worker's clock", got)
	}
}

// A worker that restarts reads the log and writes nothing for a submission the
// log already holds.
func TestSubmissionRecorderSkipsARecordedSubmissionAfterRestart(t *testing.T) {
	t.Parallel()
	first, path := newRecorder(t)
	if _, err := first.Record(recordWork("gt-a", "h1")); err != nil {
		t.Fatal(err)
	}

	again := &SubmissionRecorder{Path: path}
	wrote, err := again.Record(recordWork("gt-a", "h1"))
	if err != nil || wrote {
		t.Fatalf("after restart = %v, %v; want no record", wrote, err)
	}
	if n := len(readRecords(t, path)); n != 1 {
		t.Errorf("log holds %d records, want 1", n)
	}
}

// A log that cannot be read is an error naming the log, and nothing is written.
func TestSubmissionRecorderReportsALogItCannotRead(t *testing.T) {
	t.Parallel()
	rec, path := newRecorder(t)
	// A directory where the log belongs: every open of it fails.
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}

	wrote, err := rec.Record(recordWork("gt-a", "h1"))
	if err == nil || wrote || !strings.Contains(err.Error(), path) {
		t.Fatalf("Record = %v, %v; want no record and an error naming %s", wrote, err, path)
	}
}

// A write that fails is reported, and the submission is not remembered, so the
// next pass tries it again.
func TestSubmissionRecorderRetriesAFailedWrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	blocker := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(blocker, SubmissionsSeenFile)
	rec := &SubmissionRecorder{Path: path}

	if _, err := rec.Record(recordWork("gt-a", "h1")); err == nil {
		t.Fatal("Record into an unwritable path returned no error")
	}
	if _, err := rec.Record(recordWork("gt-a", "h1")); err == nil {
		t.Fatal("the retry after a failed write reported no error")
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if wrote, err := rec.Record(recordWork("gt-a", "h1")); err != nil || !wrote {
		t.Fatalf("after the path clears = %v, %v; want the record written", wrote, err)
	}
}

func TestSubmissionsSeenPathIsUnderTheJevRuntime(t *testing.T) {
	t.Parallel()
	got := SubmissionsSeenPath("/town")
	want := filepath.Join("/town", ".runtime", "jev", "submissions-seen.jsonl")
	if got != want {
		t.Errorf("SubmissionsSeenPath = %q, want %q", got, want)
	}
}

// TestFirstSeenInAnswersTheOldestRecordForTheKey: the first sight is the first
// record of a bead at a head, so a later write of the same key does not move
// it, and a key with no record answers zero rather than a time (gt-8yk78).
func TestFirstSeenInAnswersTheOldestRecordForTheKey(t *testing.T) {
	t.Parallel()
	path := SubmissionsSeenPath(t.TempDir())
	later := time.Date(2026, 10, 25, 12, 10, 0, 0, time.UTC)
	first := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	for _, rec := range []SubmissionRecord{
		{SeenAt: later, Bead: "gt-b", Head: "h1"},
		{SeenAt: later, Bead: "gt-a", Head: "h1"},
		{SeenAt: first, Bead: "gt-a", Head: "h1"},
		{SeenAt: later, Bead: "gt-a", Head: "h2"},
	} {
		if err := battery.Append(path, rec); err != nil {
			t.Fatalf("seeding the first-sight log: %v", err)
		}
	}
	lookup := FirstSeenIn(path)

	got, err := lookup("gt-a", "h1")
	if err != nil {
		t.Fatalf("FirstSeenIn: %v", err)
	}
	if !got.Equal(first) {
		t.Errorf("first sight = %s, want the oldest record's %s", got, first)
	}
	got, err = lookup("gt-a", "h3")
	if err != nil {
		t.Fatalf("FirstSeenIn for an unseen head: %v", err)
	}
	if !got.IsZero() {
		t.Errorf("first sight of an unseen head = %s, want zero", got)
	}
}

// TestFirstSeenInReportsALogItCannotRead: a log that exists but cannot be read
// is an error, not an empty log: the caller must not read "I saw nothing" from
// "I could not look" (gt-8yk78).
func TestFirstSeenInReportsALogItCannotRead(t *testing.T) {
	t.Parallel()
	path := SubmissionsSeenPath(t.TempDir())
	// A directory where the log belongs: every open of it fails.
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}

	if _, err := FirstSeenIn(path)("gt-a", "h1"); err == nil {
		t.Fatal("FirstSeenIn on an unreadable log = nil, want an error")
	}
}

// In-process, a log past its bound drops its older half and keeps the record
// just appended.
func TestSubmissionRecorderKeepsTheRecordJustAppendedInProcess(t *testing.T) {
	t.Parallel()
	rec, path := newRecorder(t)
	rec.bound = 1
	for _, bead := range []string{"gt-1", "gt-2", "gt-3", "gt-4"} {
		if err := battery.Append(path, SubmissionRecord{SeenAt: recordAt, Bead: bead, Head: "h"}); err != nil {
			t.Fatal(err)
		}
	}
	if wrote, err := rec.Record(recordWork("gt-a", "h1")); err != nil || !wrote {
		t.Fatalf("Record = %v, %v; want a record written", wrote, err)
	}
	var got []string
	for _, r := range readRecords(t, path) {
		got = append(got, r.Bead)
	}
	want := []string{"gt-3", "gt-4", "gt-a"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("records = %v, want %v: the older half is dropped and the fifth is kept", got, want)
	}
}

func TestSubmissionRecorderDoesNotTrimALogUnderTheBound(t *testing.T) {
	t.Parallel()
	rec, _ := newRecorder(t)
	rec.trim = func(string) (int, error) {
		return 0, errors.New("trimmed under the bound")
	}
	if wrote, err := rec.Record(recordWork("gt-a", "h1")); err != nil || !wrote {
		t.Fatalf("Record = %v, %v; want a record written", wrote, err)
	}
}

func TestSubmissionRecorderWarnsOfAFailedTrimWithTheRecordOnFile(t *testing.T) {
	t.Parallel()
	rec, path := newRecorder(t)
	rec.bound = 1
	rec.trim = func(string) (int, error) { return 0, errors.New("disk full") }
	var warned []string
	rec.Warn = func(format string, args ...any) { warned = append(warned, fmt.Sprintf(format, args...)) }

	wrote, err := rec.Record(recordWork("gt-a", "h1"))
	if !wrote || err != nil {
		t.Fatalf("Record = %v, %v; want the record written and no error: a failed trim is not a failed record", wrote, err)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "gt-a") || !strings.Contains(warned[0], "disk full") {
		t.Errorf("warnings = %q, want one naming the bead and the trim's error", warned)
	}
	if recs := readRecords(t, path); len(recs) == 0 || recs[len(recs)-1].Bead != "gt-a" {
		t.Errorf("the gt-a submission is not on file: %+v", recs)
	}
}

// A log trimOverBound cannot size or read is an error naming the log, never a
// silent skip: the caller must not read a failed trim as a trim.
func TestTrimOverBoundReportsALogItCannotSizeOrRead(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), SubmissionsSeenFile)
	dir := filepath.Join(t.TempDir(), SubmissionsSeenFile)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name  string
		path  string
		bound int64
	}{
		{"missing path fails the stat", missing, 0},
		{"directory fails the read", dir, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := &SubmissionRecorder{Path: tt.path, bound: tt.bound}
			err := rec.trimOverBound()
			if err == nil || !strings.Contains(err.Error(), tt.path) {
				t.Fatalf("trimOverBound = %v, want an error naming %s", err, tt.path)
			}
		})
	}
}
