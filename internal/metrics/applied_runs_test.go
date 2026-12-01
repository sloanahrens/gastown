package metrics

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
	"time"
)

// appliedRunA is one run that put a commit in force, at an offset an event has
// to record in UTC.
var appliedRunA = AppliedRun{RunID: "run-a", BeforeSHA: "aaa111", SHA: "bbb222",
	InstalledAt: time.Date(2026, 11, 10, 12, 0, 0, 0, time.FixedZone("ahead", 2*60*60))}

// A sync writes one install event for a run, with its commits as the refs either
// side, its id in the reason and the install time in UTC; a second sync writes
// nothing, because the log already holds the event.
func TestRecordAppliedRunsWritesTheRunOnce(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	env := installReceiptsEnv(town, nil, nil)
	res, err := RecordAppliedRuns(env, "ace", []AppliedRun{appliedRunA}, nil)
	if err != nil {
		t.Fatalf("first sync: %v", err)
	}
	if res.Recorded != 1 || res.Skipped != 0 {
		t.Fatalf("first sync = %+v, want 1 recorded and 0 skipped", res)
	}
	records := recordedInstallRecords(t, town)
	if len(records) != 1 {
		t.Fatalf("%d records, want 1: %#v", len(records), records)
	}
	rec := records[0]
	if rec.Kind != "install" || rec.BeforeRef != "aaa111" || rec.AfterRef != "bbb222" || rec.Commit != "bbb222" ||
		rec.TS.Format(time.RFC3339) != "2026-11-10T10:00:00Z" || rec.Reason != "applied bbb222 (run run-a)" ||
		rec.Source != ".runtime/update" || rec.Actor != "ace" {
		t.Errorf("record = %#v, want the install event of appliedRunA", rec)
	}
	if res, err = RecordAppliedRuns(env, "ace", []AppliedRun{appliedRunA}, nil); err != nil || res.Recorded != 0 || res.Skipped != 1 {
		t.Fatalf("second sync = %+v, %v; want 0 recorded and 1 skipped", res, err)
	}
	if got := recordedInstallRecords(t, town); len(got) != 1 {
		t.Fatalf("second sync left %d records, want the 1 the first wrote", len(got))
	}
}

// A run the sync cannot use is reported on one line and the run beside it still
// records: an empty commit or a zero install time is not an event.
func TestRecordAppliedRunsLogsAndSkipsARunItCannotUse(t *testing.T) {
	t.Parallel()
	tests := []struct {
		run  AppliedRun
		want string
	}{
		{AppliedRun{RunID: "run-bad", InstalledAt: appliedRunA.InstalledAt}, "no commit sha"},
		{AppliedRun{RunID: "run-bad", SHA: "bbb222"}, "no install time"},
	}
	for _, tc := range tests {
		t.Run(tc.want, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			var logged []string
			res, err := RecordAppliedRuns(installReceiptsEnv(town, nil, nil), "ace",
				[]AppliedRun{tc.run, appliedRunA}, func(line string) { logged = append(logged, line) })
			if err != nil {
				t.Fatalf("sync: %v", err)
			}
			if res.Recorded != 1 {
				t.Fatalf("recorded = %d, want the one usable run", res.Recorded)
			}
			if len(logged) != 1 || !strings.Contains(logged[0], "run-bad") || !strings.Contains(logged[0], tc.want) {
				t.Fatalf("logged %q, want one line naming run-bad and %q", logged, tc.want)
			}
			if got := recordedInstallRecords(t, town); len(got) != 1 || got[0].AfterRef != "bbb222" {
				t.Fatalf("records = %#v, want the usable run recorded", got)
			}
		})
	}
}

// A refused sync appends nothing: a log it cannot read or hold, an append the
// writer refuses, and a sync with no actor or no reader each come back as an error.
func TestRecordAppliedRunsRefuses(t *testing.T) {
	t.Parallel()
	runs := []AppliedRun{appliedRunA}
	tests := []struct {
		name string
		run  func(t *testing.T) error
		want string
	}{
		{"unreadable log", func(t *testing.T) error {
			files := map[string]string{".runtime/metrics/regime-events.jsonl": "not a record\n"}
			_, err := RecordAppliedRuns(installReceiptsEnv(t.TempDir(), files, nil), "ace", runs, nil)
			return err
		}, "regime-events.jsonl"},
		{"held log", func(t *testing.T) error {
			town := t.TempDir()
			holder, err := AcquireTownLock(RegimeEventsPath(town) + ".lock")
			if err != nil {
				t.Fatalf("holding the log: %v", err)
			}
			_, err = RecordAppliedRuns(installReceiptsEnv(town, nil, nil), "ace", runs, nil)
			if !errors.Is(err, ErrLockHeld) {
				t.Errorf("err = %v, want the held log refused", err)
			}
			if _, statErr := os.Stat(RegimeEventsPath(town)); !errors.Is(statErr, fs.ErrNotExist) {
				t.Errorf("a refused sync wrote the log (%v)", statErr)
			}
			if relErr := holder.Release(); relErr != nil {
				t.Fatalf("releasing the log: %v", relErr)
			}
			return err
		}, "held"},
		{"failed append", func(t *testing.T) error {
			town := t.TempDir()
			_, err := recordAppliedRuns(installReceiptsEnv(town, nil, nil), RegimeEventsPath(town), "ace", runs, nil,
				func(RegimeEventRecord) error { return errors.New("disk full") })
			return err
		}, "disk full"},
		{"no actor", func(t *testing.T) error {
			_, err := RecordAppliedRuns(installReceiptsEnv(t.TempDir(), nil, nil), " ", runs, nil)
			return err
		}, "no actor"},
		{"no reader", func(t *testing.T) error {
			_, err := RecordAppliedRuns(Env{Town: t.TempDir()}, "ace", runs, nil)
			return err
		}, "ReadFile"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := tc.run(t); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to name %q", err, tc.want)
			}
		})
	}
}
