package daemon

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/steveyegge/gastown/internal/peopleeater"
)

var errWeeklyDown, errFileDown = errors.New("weekly down"), errors.New("file down")

// ideaStep is one call: the week reported, the errors returned, and what the call must do.
type ideaStep struct {
	week, set, errPre string
	weekErr, fileErr  error
	errIs             error
	files             bool
}

func tryReport(week string) peopleeater.Weekly {
	idea := peopleeater.WeeklyIdea{Idea: peopleeater.WeeklyIdeaText{Title: week, Link: week}, Sheet: &peopleeater.WeeklySheet{Lean: "try"}}
	return peopleeater.Weekly{Scores: peopleeater.WeeklyScores{Week: week, Ideas: []peopleeater.WeeklyIdea{idea}}}
}

func TestFileWeeklyIdeas(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name  string
		filed string
		steps []ideaStep
	}{
		{"unfiled week files once, repeat only fetches", "", []ideaStep{{week: "W51", files: true, set: "W51"}, {week: "W51", set: "W51"}}},
		{"new week files again, empty week files nothing", "W50", []ideaStep{{week: "W51", files: true, set: "W51"}, {set: "W51"}, {week: "W52", files: true, set: "W52"}}},
		{"failures are wrapped, failed file retries", "W50", []ideaStep{
			{weekErr: errWeeklyDown, errPre: "people_eater: weekly:", errIs: errWeeklyDown, set: "W50"},
			{week: "W51", fileErr: errFileDown, files: true, errPre: "people_eater: file ideas:", errIs: errFileDown, set: "W50"},
			{week: "W51", files: true, set: "W51"},
		}},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var cur ideaStep
			var weekly, files int
			s := ideaSeams{
				weekly: func(context.Context, string) (peopleeater.Weekly, error) {
					weekly++
					return tryReport(cur.week), cur.weekErr
				},
				file: func(_ context.Context, week string, ideas []peopleeater.WeeklyIdeaText) ([]string, error) {
					files++
					if want := peopleeater.TryIdeas(tryReport(cur.week)); week != cur.week || !reflect.DeepEqual(ideas, want) {
						t.Errorf("file(%q, %+v); want week %q and ideas %+v", week, ideas, cur.week, want)
					}
					return nil, cur.fileErr
				},
			}
			st := &ideaState{filedWeek: tc.filed}
			for i, step := range tc.steps {
				cur = step
				before := files
				err := fileWeeklyIdeas(context.Background(), st, s, "token")
				if weekly != i+1 || (files > before) != step.files {
					t.Fatalf("step %d: weekly calls = %d, file called = %t; want %d and %t", i, weekly, files > before, i+1, step.files)
				}
				if step.errPre == "" && err != nil || step.errPre != "" && (err == nil || !strings.HasPrefix(err.Error(), step.errPre) || !errors.Is(err, step.errIs)) {
					t.Fatalf("step %d: err = %v; want one starting %q wrapping %v", i, err, step.errPre, step.errIs)
				}
				if st.filedWeek != step.set {
					t.Fatalf("step %d: filedWeek = %q; want %q", i, st.filedWeek, step.set)
				}
			}
		})
	}
}

var recordingWeeklyReport = peopleeater.Weekly{Month: "2026-12", CommittedMicros: 1, Scores: peopleeater.WeeklyScores{Week: "2026-W52"}}

// TestRecordingWeeklyWritesTheReport: a good fetch writes the record at the daemon's clock and returns the weekly it fetched (gt-ym0s0a).
func TestRecordingWeeklyWritesTheReport(t *testing.T) {
	t.Parallel()
	town, now := t.TempDir(), time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	d := &Daemon{config: &Config{TownRoot: town}, logger: discardLogger, clock: clockwork.NewFakeClockAt(now)}
	got, err := d.recordingWeekly(func(context.Context, string) (peopleeater.Weekly, error) { return recordingWeeklyReport, nil })(t.Context(), "tok-test-0000")
	if err != nil || !reflect.DeepEqual(got, recordingWeeklyReport) {
		t.Fatalf("the wrapper returned %+v, %v; want the fetched report and nil", got, err)
	}
	if rec, err := peopleeater.ReadWeekly(town); err != nil || !rec.At.Equal(now) || rec.Weekly.Scores.Week != recordingWeeklyReport.Scores.Week {
		t.Errorf("record = %+v, %v; want At %v and week %q", rec, err, now, recordingWeeklyReport.Scores.Week)
	}
}

// TestRecordingWeeklyKeepsTheFileWhenTheFetchFails: a failed fetch returns its error unchanged and leaves the earlier record (gt-ym0s0a).
func TestRecordingWeeklyKeepsTheFileWhenTheFetchFails(t *testing.T) {
	t.Parallel()
	town, earlier := t.TempDir(), time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	if err := peopleeater.WriteWeekly(town, peopleeater.WeeklyRecord{At: earlier, Weekly: recordingWeeklyReport}); err != nil {
		t.Fatal(err)
	}
	d := &Daemon{config: &Config{TownRoot: town}, logger: discardLogger, clock: clockwork.NewFakeClockAt(earlier.Add(24 * time.Hour))}
	fetchErr := errors.New("peopleeater: weekly endpoint answered HTTP 503")
	if _, err := d.recordingWeekly(func(context.Context, string) (peopleeater.Weekly, error) { return peopleeater.Weekly{}, fetchErr })(t.Context(), "tok-test-0000"); err != fetchErr {
		t.Fatalf("the wrapper returned %v, want %v unchanged", err, fetchErr)
	}
	if rec, err := peopleeater.ReadWeekly(town); err != nil || !rec.At.Equal(earlier) {
		t.Errorf("record = %+v, %v; want the earlier record at %v", rec, err, earlier)
	}
}

// TestRecordingWeeklyLogsAWriteItCannotMake: a write that cannot happen is logged as people_eater: weekly report: and the weekly is returned with no error, and a regular file where the record directory goes makes the write fail (gt-ym0s0a).
func TestRecordingWeeklyLogsAWriteItCannotMake(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := os.MkdirAll(filepath.Join(town, ".runtime"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(town, ".runtime", "people-eater"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(&logged, "", 0), clock: clockwork.NewFakeClockAt(time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC))}
	got, err := d.recordingWeekly(func(context.Context, string) (peopleeater.Weekly, error) { return recordingWeeklyReport, nil })(t.Context(), "tok-test-0000")
	if err != nil || got.Scores.Week != recordingWeeklyReport.Scores.Week {
		t.Fatalf("the wrapper returned week %q, %v; want %q and nil", got.Scores.Week, err, recordingWeeklyReport.Scores.Week)
	}
	if !strings.Contains(logged.String(), "people_eater: weekly report: ") {
		t.Errorf("the failed write logged %q, want a people_eater: weekly report: line", logged.String())
	}
}
