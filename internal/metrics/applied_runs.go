package metrics

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// The applied update runs: one per run the update history holds.
// RecordAppliedRuns records each run that put a commit in force as one install
// regime event, in the manner of the install receipts, so a cluster update is
// logged even though the installer wrote no receipt for it; a second run records
// nothing because the event's (kind, ts, after_ref) is already in the log.
//
// A run is untrusted input: one with no commit or no install time is reported on
// the log it is given and skipped, and the other runs record. The record is read
// first under its lock, so a record that cannot be read fails the run rather than
// replaying every run into it, and the town-metrics hour and a backfill cannot
// both read it empty and append the same event.

// AppliedRun is one update run that put a commit in force: which run it was, the
// commit before and after, and when it installed.
type AppliedRun struct {
	RunID       string
	BeforeSHA   string
	SHA         string
	InstalledAt time.Time
}

// appliedRunSource is the record a run's event names as its source.
const appliedRunSource = ".runtime/update"

// RecordAppliedRuns appends one install regime event for each applied run the
// town's regime log does not already hold, and returns what it did. logLine is
// told one line per run it cannot use; the others record. An append the writer
// refuses ends the run with its error, and the lines already written stay.
func RecordAppliedRuns(env Env, actor string, runs []AppliedRun, logLine func(string)) (ReceiptsResult, error) {
	path := RegimeEventsPath(env.Town)
	return recordAppliedRuns(env, path, actor, runs, logLine, func(rec RegimeEventRecord) error {
		return RecordRegimeEvent(path, rec)
	})
}

// recordAppliedRuns is RecordAppliedRuns through the record's writer, so a test
// drives a log the append is refused by. The lock is path plus ".lock", held
// from the read of the record to the last append.
func recordAppliedRuns(env Env, path, actor string, runs []AppliedRun, logLine func(string), record func(RegimeEventRecord) error) (res ReceiptsResult, err error) {
	if env.ReadFile == nil {
		return res, errors.New("applied runs: Env.ReadFile is unset")
	}
	actor = strings.TrimSpace(actor)
	if actor == "" {
		return res, errors.New("applied runs: no actor to record the events under")
	}
	if logLine == nil {
		logLine = func(string) {}
	}
	lock, err := AcquireTownLock(path + ".lock")
	if err != nil {
		return res, fmt.Errorf("applied runs: locking the regime log %s: %w", path, err)
	}
	defer func() {
		if rerr := lock.Release(); rerr != nil && err == nil {
			err = fmt.Errorf("applied runs: releasing the lock on %s: %w", path, rerr)
		}
	}()
	seen, err := recordedEventKeys(env.ReadFile, path)
	if err != nil {
		return res, err
	}
	for _, run := range runs {
		rec, err := appliedRunRegimeEvent(run, actor)
		if err != nil {
			logLine(fmt.Sprintf("applied runs: run %q: %v", run.RunID, err))
			continue
		}
		key := regimeRecordKeyOf(rec)
		if _, dup := seen[key]; dup {
			res.Skipped++
			continue
		}
		seen[key] = struct{}{}
		if err := record(rec); err != nil {
			return res, err
		}
		res.Recorded++
	}
	return res, nil
}

// appliedRunRegimeEvent builds the install regime event for one applied run, its
// commit the ref after the change and the commit before it the ref before.
func appliedRunRegimeEvent(run AppliedRun, actor string) (RegimeEventRecord, error) {
	sha := strings.TrimSpace(run.SHA)
	if sha == "" {
		return RegimeEventRecord{}, errors.New("no commit sha")
	}
	if run.InstalledAt.IsZero() {
		return RegimeEventRecord{}, errors.New("no install time")
	}
	reason := "applied " + sha
	if id := strings.TrimSpace(run.RunID); id != "" {
		reason += " (run " + id + ")"
	}
	return RegimeEventRecord{
		TS:        run.InstalledAt.UTC(),
		Kind:      "install",
		BeforeRef: strings.TrimSpace(run.BeforeSHA),
		AfterRef:  sha,
		Commit:    sha,
		Reason:    reason,
		Actor:     actor,
		Source:    appliedRunSource,
	}, nil
}
