package daemon

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/steveyegge/gastown/internal/peopleeater"
)

// TestRecordingWeeklyWritesTheReport: the record carries the daemon clock's now and the report it was given (gt-ym0s0a).
func TestRecordingWeeklyWritesTheReport(t *testing.T) {
	t.Parallel()
	town, now := t.TempDir(), time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	d := &Daemon{config: &Config{TownRoot: town}, logger: discardLogger, clock: clockwork.NewFakeClockAt(now)}
	d.recordPeopleEaterWeekly(peopleeater.Weekly{Month: "2026-12"})
	if rec, err := peopleeater.ReadWeekly(town); err != nil || !rec.At.Equal(now) || rec.Weekly.Month != "2026-12" {
		t.Errorf("record = %+v, %v; want At %v and month 2026-12", rec, err, now)
	}
}

// TestRecordingWeeklyLogsAWriteItCannotMake: a regular file at <town>/.runtime/people-eater makes the write fail, which is logged (gt-ym0s0a).
func TestRecordingWeeklyLogsAWriteItCannotMake(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := os.MkdirAll(filepath.Join(town, ".runtime"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(town, ".runtime", "people-eater"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(&logged, "", 0), clock: clockwork.NewFakeClockAt(time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC))}
	d.recordPeopleEaterWeekly(peopleeater.Weekly{})
	if !strings.Contains(logged.String(), "people_eater: weekly report: ") {
		t.Errorf("the failed write logged %q, want a people_eater: weekly report: line", logged.String())
	}
}
