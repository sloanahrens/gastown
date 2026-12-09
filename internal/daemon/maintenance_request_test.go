package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/reconcile"
	"github.com/steveyegge/gastown/internal/update"
)

// outsideRequestNow is mid-afternoon, hours after a 03:00 window closed.
var outsideRequestNow = time.Date(2026, 10, 1, 14, 0, 0, 0, time.UTC)

// maintenanceWindowAt is a patrol config whose maintenance window starts at
// window.
func maintenanceWindowAt(window string) *DaemonPatrolConfig {
	return &DaemonPatrolConfig{
		Type: "daemon-patrol-config", Version: 1,
		Patrols: &PatrolsConfig{
			ScheduledMaintenance: &ScheduledMaintenanceConfig{Enabled: true, Window: window},
		},
	}
}

// requestDaemon is a daemon on a 03:00 window with one database, gc'd two
// hours before now against an empty old-gen baseline, so a cycle that runs
// finds it due.
func requestDaemon(t *testing.T, now time.Time) (*Daemon, *gcFakes) {
	d, f, _ := requestDaemonWithLogs(t, now)
	return d, f
}

// requestDaemonWithLogs is requestDaemon plus the daemon's log buffer.
func requestDaemonWithLogs(t *testing.T, now time.Time) (*Daemon, *gcFakes, *bytes.Buffer) {
	t.Helper()
	d, logs := gcTestDaemon(t)
	f := withGCFakes(t, d)
	f.sizes = map[string]gcMeasure{"hq": {631 * mib, 500 * mib}}
	d.patrolConfig = maintenanceWindowAt("03:00")
	d.maint.now = func() time.Time { return now }
	recordCatchUpGC(t, d, "hq", now.Add(-2*time.Hour))
	return d, f, logs
}

// recordCatchUpGC seeds a database's last patrol gc at.
func recordCatchUpGC(t *testing.T, d *Daemon, db string, at time.Time) {
	t.Helper()
	if err := recordMaintenanceGCRun(d.config.TownRoot, db, gcMeasure{}, gcMeasure{}, at); err != nil {
		t.Fatal(err)
	}
}

// requestTickAndCycle runs one poll tick and then the gc cycle it dispatched,
// if any. Production dispatches a cycle off the heartbeat loop; holding it
// here and running it after the tick returns means a test's assertions never
// depend on how fast the dispatch seam runs it. A test asserting that no cycle
// was dispatched uses runScheduledMaintenance directly with the inline fake.
func requestTickAndCycle(t *testing.T, d *Daemon) {
	t.Helper()
	var cycle func()
	prev := d.maint.dispatch
	d.maint.dispatch = func(fn func()) { cycle = fn }
	defer func() { d.maint.dispatch = prev }()
	d.runScheduledMaintenance()
	if cycle != nil {
		cycle()
	}
}

// requestTickSeq assigns a fresh run id to the request each test files.
var requestTickSeq atomic.Int64

// standbyRequestTick runs one scheduled_maintenance tick with a fresh request
// file. The cycle itself is tested through dueCycleTick; the standby tests use
// this to drive the tick that answers the request.
func standbyRequestTick(t *testing.T, d *Daemon) {
	t.Helper()
	now := d.maintenance().now()
	writeRequestFile(t, d, fmt.Sprintf("run-test-%d", requestTickSeq.Add(1)), now)
	d.runScheduledMaintenance()
}

// dueCycleTick runs the production tick and then starts the maintenance cycle
// the way the reconciler does (gt-auuivw). The tick has no request file, so the
// stale-gc check, the squash check and its other per-tick work run exactly as
// production runs them; the cycle is started by reconcilerStartCycle, which
// lists the databases and dispatches it. The observation it starts for is one
// overdue archive duty: no backup night on disk settles that duty, so a test
// that seeds tonight's backup still starts its cycle. The reconciler patrol is
// made live by setting only Enabled and Shadow on d.patrolConfig's reconciler
// block, leaving the test's other settings in place. The duty record the
// reconciler pass writes before starting is recorded here, holding this one
// archive observation and nothing else, since reconcilerStartable refuses a
// duty the record does not hold.
func dueCycleTick(t *testing.T, d *Daemon) {
	t.Helper()
	d.runScheduledMaintenance()

	if d.patrolConfig == nil || d.patrolConfig.Patrols == nil {
		t.Fatal("dueCycleTick needs a patrol config with patrols; none was set")
	}
	live := false
	if d.patrolConfig.Patrols.Reconciler == nil {
		d.patrolConfig.Patrols.Reconciler = &config.ReconcilerConfig{}
	}
	d.patrolConfig.Patrols.Reconciler.Enabled = true
	d.patrolConfig.Patrols.Reconciler.Shadow = &live
	now := d.maintenance().now()
	obs := []reconcile.Observation{{Duty: config.ReconcilerDutyArchive, Verdict: reconcile.VerdictOverdue}}
	if err := WriteDutyState(d.config.TownRoot, now, obs, nil); err != nil {
		t.Fatalf("record the archive duty the reconciler starts from: %v", err)
	}
	d.reconcilerStartCycle(now, obs)
}

// blockResultPath puts a directory where the result belongs, so the answer's
// write fails.
func blockResultPath(t *testing.T, d *Daemon) string {
	t.Helper()
	dir := update.Dir(d.config.TownRoot)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := resultPath(dir)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// writeRequestFile puts a request for runID in d's update directory.
func writeRequestFile(t *testing.T, d *Daemon, runID string, at time.Time) string {
	t.Helper()
	dir := update.Dir(d.config.TownRoot)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(update.RequestFile{RunID: runID, At: at})
	if err != nil {
		t.Fatal(err)
	}
	path := requestPath(dir)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// readRequestResult decodes the answer the daemon left in d's update directory.
func readRequestResult(t *testing.T, d *Daemon) update.MaintenanceResult {
	t.Helper()
	data, err := os.ReadFile(resultPath(update.Dir(d.config.TownRoot)))
	if err != nil {
		t.Fatalf("read result: %v", err)
	}
	var res update.MaintenanceResult
	if err := json.Unmarshal(data, &res); err != nil {
		t.Fatalf("parse result: %v", err)
	}
	return res
}

// Under either standby the tick starts no cycle and answers the request
// deferred, naming the standby, instead of leaving the job to time out.
func TestMaintenanceRequestUnderStandbyAnswersDeferred(t *testing.T) {
	t.Parallel()
	for _, c := range standbyConditions {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d, f := requestDaemon(t, outsideRequestNow)
			c.set(t, d, outsideRequestNow)
			path := writeRequestFile(t, d, "run-standby", outsideRequestNow)

			d.runScheduledMaintenance()

			if len(f.gcCalls) != 0 {
				t.Errorf("gc calls = %v under %s, want none", f.gcCalls, c.name)
			}
			res := readRequestResult(t, d)
			if res.RunID != "run-standby" || res.Outcome != "deferred" {
				t.Errorf("result = %+v, want run-standby deferred", res)
			}
			wantDetail := "ESTOP"
			if c.name == "waned Ring" {
				wantDetail = "Ring waned"
			}
			if !strings.Contains(res.Detail, wantDetail) {
				t.Errorf("detail = %q, want it to name %q", res.Detail, wantDetail)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("request file still there under %s: %v", c.name, err)
			}
		})
	}
}

// A maintenance request found outside a standby is answered failed as retired
// and runs no cycle: the reconciler starts the cycle when a duty is due.
func TestMaintenanceRequestOutsideStandbyIsAnsweredRetired(t *testing.T) {
	t.Parallel()
	d, f := requestDaemon(t, outsideRequestNow)
	archived := 0
	d.maint.archiveRead = func(context.Context, *Daemon, string, map[string]struct{}) ([]archiveCommit, error) {
		archived++
		return nil, nil
	}
	path := writeRequestFile(t, d, "run-retired", outsideRequestNow)

	d.runScheduledMaintenance()

	const detail = "the maintenance request is retired: the reconciler starts the cycle when a duty is due"
	res := readRequestResult(t, d)
	if res.RunID != "run-retired" || res.Outcome != "failed" || res.Detail != detail {
		t.Errorf("result = %+v, want run-retired failed with %q", res, detail)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("request file still there after the retired answer: %v", err)
	}
	if len(f.gcCalls) != 0 || len(f.backupCalls) != 0 || archived != 0 {
		t.Errorf("a retired request ran gc %v, backup %v, archive %d; want no cycle", f.gcCalls, f.backupCalls, archived)
	}
}

// recordingRequestFiles records every file operation in order so the
// result-before-remove order is visible, and fails the write on demand.
type recordingRequestFiles struct {
	events      []string
	read        []byte
	readErr     error
	writeErr    error
	removeErr   error
	written     []byte
	writtenPath string
}

func (f *recordingRequestFiles) ReadFile(path string) ([]byte, error) {
	f.events = append(f.events, "read "+filepath.Base(path))
	if f.readErr != nil {
		return nil, f.readErr
	}
	if f.read == nil {
		return nil, os.ErrNotExist
	}
	return f.read, nil
}

func (f *recordingRequestFiles) WriteFile(path string, data []byte, mode os.FileMode) error {
	f.events = append(f.events, fmt.Sprintf("write %s %04o", filepath.Base(path), mode))
	if f.writeErr != nil {
		return f.writeErr
	}
	f.written, f.writtenPath = data, path
	return nil
}

func (f *recordingRequestFiles) Remove(path string) error {
	f.events = append(f.events, "remove "+filepath.Base(path))
	return f.removeErr
}

// requestBytes is the JSON of a request for runID.
func requestBytes(t *testing.T, runID string) []byte {
	t.Helper()
	data, err := json.Marshal(update.RequestFile{RunID: runID, At: outsideRequestNow})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// The result is on disk before the request goes: a job polling for the
// request's disappearance never finds it gone with no answer.
func TestFinishMaintenanceRequestWritesResultThenRemovesIt(t *testing.T) {
	t.Parallel()
	at := outsideRequestNow

	for _, tc := range []struct {
		name    string
		outcome maintenanceGCOutcome
		want    string
	}{
		{"completed", gcOutcomeCompleted, "completed"},
		{"failed", gcOutcomeFailed, "failed"},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &recordingRequestFiles{read: requestBytes(t, "run-7")}
			if err := finishMaintenanceRequest(f, "/update", at, "run-7", tc.outcome, "the reason"); err != nil {
				t.Fatalf("finish: %v", err)
			}
			want := []string{"write " + update.ResultFileName + " 0600", "read " + update.RequestFileName, "remove " + update.RequestFileName}
			if got := strings.Join(f.events, ","); got != strings.Join(want, ",") {
				t.Errorf("events = %v, want %v — the result before the request", f.events, want)
			}
			var res update.MaintenanceResult
			if err := json.Unmarshal(f.written, &res); err != nil {
				t.Fatalf("decode result: %v", err)
			}
			if res.RunID != "run-7" || res.Outcome != tc.want || res.Detail != "the reason" || !res.At.Equal(at) {
				t.Errorf("result = %+v, want run-7 %s at %v with the detail", res, tc.want, at)
			}
			if wantPath := filepath.Join("/update", update.ResultFileName); f.writtenPath != wantPath {
				t.Errorf("wrote %s, want %s", f.writtenPath, wantPath)
			}
		})
	}

	for _, outcome := range []maintenanceGCOutcome{gcOutcomeDeferred, gcOutcomeInterrupted} {
		outcome := outcome
		t.Run(outcome.String()+" touches nothing", func(t *testing.T) {
			t.Parallel()
			f := &recordingRequestFiles{}
			if err := finishMaintenanceRequest(f, "/update", at, "run-7", outcome, "why"); err != nil {
				t.Errorf("finish: %v", err)
			}
			if len(f.events) != 0 {
				t.Errorf("%v touched the files: %v", outcome, f.events)
			}
		})
	}

	t.Run("a write error leaves the request", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("disk full")
		f := &recordingRequestFiles{writeErr: boom}
		err := finishMaintenanceRequest(f, "/update", at, "run-7", gcOutcomeCompleted, "")
		if !errors.Is(err, boom) {
			t.Fatalf("error = %v, want the write error", err)
		}
		for _, e := range f.events {
			if strings.HasPrefix(e, "remove") {
				t.Errorf("the request was removed after a failed result write: %v", f.events)
			}
		}
	})

	t.Run("a request already gone counts as answered", func(t *testing.T) {
		t.Parallel()
		f := &recordingRequestFiles{}
		if err := finishMaintenanceRequest(f, "/update", at, "run-7", gcOutcomeCompleted, ""); err != nil {
			t.Errorf("finish: %v, want nil when the request is already gone", err)
		}
		for _, e := range f.events {
			if strings.HasPrefix(e, "remove") {
				t.Errorf("removal was attempted for a request already gone: %v", f.events)
			}
		}
	})

	t.Run("a newer request for another run survives", func(t *testing.T) {
		t.Parallel()
		f := &recordingRequestFiles{read: requestBytes(t, "run-8")}
		if err := finishMaintenanceRequest(f, "/update", at, "run-7", gcOutcomeCompleted, ""); err != nil {
			t.Errorf("finish: %v, want nil — the answer to run-7 is still written", err)
		}
		for _, e := range f.events {
			if strings.HasPrefix(e, "remove") {
				t.Errorf("answering run-7 removed run-8's request: %v", f.events)
			}
		}
	})

	t.Run("a file that no longer parses is left for the tick", func(t *testing.T) {
		t.Parallel()
		f := &recordingRequestFiles{read: []byte("{not json")}
		if err := finishMaintenanceRequest(f, "/update", at, "run-7", gcOutcomeCompleted, ""); err != nil {
			t.Errorf("finish: %v, want nil — the answer to run-7 is still written", err)
		}
		for _, e := range f.events {
			if strings.HasPrefix(e, "remove") {
				t.Errorf("a malformed file was removed by the answer: %v", f.events)
			}
		}
	})

	t.Run("an unreadable request is left in place", func(t *testing.T) {
		t.Parallel()
		readErr := errors.New("permission denied")
		f := &recordingRequestFiles{readErr: readErr}
		err := finishMaintenanceRequest(f, "/update", at, "run-7", gcOutcomeCompleted, "")
		if !errors.Is(err, readErr) {
			t.Fatalf("error = %v, want the read error", err)
		}
		for _, e := range f.events {
			if strings.HasPrefix(e, "remove") {
				t.Errorf("an unreadable request was removed: %v", f.events)
			}
		}
	})

	t.Run("a remove error is returned after the result", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("read-only directory")
		f := &recordingRequestFiles{read: requestBytes(t, "run-7"), removeErr: boom}
		err := finishMaintenanceRequest(f, "/update", at, "run-7", gcOutcomeCompleted, "")
		if !errors.Is(err, boom) {
			t.Fatalf("error = %v, want the remove error", err)
		}
		want := []string{"write " + update.ResultFileName + " 0600", "read " + update.RequestFileName, "remove " + update.RequestFileName}
		if got := strings.Join(f.events, ","); got != strings.Join(want, ",") {
			t.Errorf("events = %v, want %v", f.events, want)
		}
	})

	t.Run("an unencodable time fails before writing", func(t *testing.T) {
		t.Parallel()
		f := &recordingRequestFiles{}
		// JSON cannot carry a year outside [0, 9999]; the job could not parse
		// such a result, so the write is skipped.
		far := time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
		if err := finishMaintenanceRequest(f, "/update", far, "run-7", gcOutcomeCompleted, ""); err == nil {
			t.Fatal("an unencodable result time returned no error")
		}
		if len(f.events) != 0 {
			t.Errorf("files were touched before the encode failed: %v", f.events)
		}
	})
}

// readMaintenanceRequest tells a missing request from one it cannot answer.
func TestReadMaintenanceRequest(t *testing.T) {
	t.Parallel()
	valid, err := json.Marshal(update.RequestFile{RunID: "run-1", At: outsideRequestNow})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name       string
		files      *recordingRequestFiles
		ok         bool
		malformed  bool
		invalid    bool
		wantErr    bool
		wantRunID  string
		wantPrefix string // the message the update job has always read
	}{
		{name: "no file", files: &recordingRequestFiles{}},
		{name: "valid", files: &recordingRequestFiles{read: valid}, ok: true, wantRunID: "run-1"},
		{name: "allowed punctuation", files: &recordingRequestFiles{read: []byte(`{"run_id":"run.1-a_b"}`)}, ok: true, wantRunID: "run.1-a_b"},
		{name: "64 characters", files: &recordingRequestFiles{read: []byte(`{"run_id":"` + strings.Repeat("a", 64) + `"}`)}, ok: true, wantRunID: strings.Repeat("a", 64)},
		{name: "unparseable", files: &recordingRequestFiles{read: []byte("{")}, malformed: true, wantErr: true, wantPrefix: "malformed maintenance request: parse /update/maintenance-request: "},
		{name: "no run id", files: &recordingRequestFiles{read: []byte(`{"at":"2026-10-01T14:00:00Z"}`)}, malformed: true, wantErr: true, wantPrefix: "malformed maintenance request: /update/maintenance-request has no run id"},
		{name: "run id too long", files: &recordingRequestFiles{read: []byte(`{"run_id":"` + strings.Repeat("a", 65) + `"}`)}, invalid: true, wantErr: true, wantPrefix: "invalid maintenance run id: /update/maintenance-request"},
		{name: "run id with a slash", files: &recordingRequestFiles{read: []byte(`{"run_id":"run/1"}`)}, invalid: true, wantErr: true, wantPrefix: "invalid maintenance run id: /update/maintenance-request"},
		{name: "run id with a newline", files: &recordingRequestFiles{read: []byte(`{"run_id":"run\n1"}`)}, invalid: true, wantErr: true, wantPrefix: "invalid maintenance run id: /update/maintenance-request"},
		{name: "unreadable", files: &recordingRequestFiles{readErr: errors.New("permission denied")}, wantErr: true},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req, ok, err := readMaintenanceRequest(tc.files, "/update")
			if ok != tc.ok {
				t.Errorf("ok = %v, want %v", ok, tc.ok)
			}
			if (err != nil) != tc.wantErr {
				t.Errorf("error = %v, want error: %v", err, tc.wantErr)
			}
			if got := errors.Is(err, errMalformedRequest); got != tc.malformed {
				t.Errorf("malformed = %v, want %v (err=%v)", got, tc.malformed, err)
			}
			if got := errors.Is(err, errInvalidRunID); got != tc.invalid {
				t.Errorf("invalid run id = %v, want %v (err=%v)", got, tc.invalid, err)
			}
			if tc.wantPrefix != "" && (err == nil || !strings.HasPrefix(err.Error(), tc.wantPrefix)) {
				t.Errorf("error = %q, want it to start %q", err, tc.wantPrefix)
			}
			if tc.ok && req.RunID != tc.wantRunID {
				t.Errorf("run id = %q, want %q", req.RunID, tc.wantRunID)
			}
		})
	}
}

// A request the tick cannot answer is removed and the tick runs as if there
// were none; an inactive patrol answers it failed rather than leaving the job
// waiting.
func TestMaintenanceRequestMalformedOrPatrolInactive(t *testing.T) {
	t.Parallel()

	t.Run("malformed request is removed", func(t *testing.T) {
		t.Parallel()
		d, f := requestDaemon(t, gcTestNow) // inside the 03:00 window
		dir := update.Dir(d.config.TownRoot)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := requestPath(dir)
		if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}

		requestTickAndCycle(t, d)

		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("malformed request still there: %v", err)
		}
		// As if there were none: a tick with no request starts no cycle.
		if len(f.gcCalls) != 0 {
			t.Errorf("gc calls = %q — the tick must start no cycle without a request", f.gcCalls)
		}
		if _, err := os.Stat(resultPath(dir)); !os.IsNotExist(err) {
			t.Errorf("a malformed request was answered with a result")
		}
	})

	t.Run("unreadable request is left for the next tick", func(t *testing.T) {
		t.Parallel()
		d, _ := requestDaemon(t, outsideRequestNow)
		dir := update.Dir(d.config.TownRoot)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := requestPath(dir)
		// A directory at the request path makes the read fail without the
		// file being malformed.
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}

		d.runScheduledMaintenance()

		if _, err := os.Stat(path); err != nil {
			t.Errorf("an unreadable request was removed: %v", err)
		}
		if _, err := os.Stat(resultPath(dir)); !os.IsNotExist(err) {
			t.Errorf("an unreadable request was answered with a result")
		}
	})

	t.Run("inactive patrol is answered failed and removed", func(t *testing.T) {
		t.Parallel()
		d, f := requestDaemon(t, outsideRequestNow)
		d.patrolConfig = maintenanceWindowAt("03:00")
		d.patrolConfig.Patrols.ScheduledMaintenance.Enabled = false
		path := writeRequestFile(t, d, "run-off", outsideRequestNow)

		d.runScheduledMaintenance()

		if len(f.gcCalls) != 0 {
			t.Errorf("gc calls = %v with the patrol inactive", f.gcCalls)
		}
		res := readRequestResult(t, d)
		if res.RunID != "run-off" || res.Outcome != "failed" || !strings.Contains(res.Detail, "not active") {
			t.Errorf("result = %+v, want run-off failed naming the inactive patrol", res)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("request still there after the patrol answered it: %v", err)
		}
	})
}

// The untrusted run id is never echoed: an id over the bound or outside
// [A-Za-z0-9._-] is answered with an id-less failed result and removed.
func TestMaintenanceRequestRunIDIsBounded(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, runID string }{
		{"too long", strings.Repeat("a", 65)},
		{"a slash", "run/1"},
		{"a newline", "run-1\nscheduled_maintenance: WARNING: forged"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, f, logs := requestDaemonWithLogs(t, outsideRequestNow)
			path := writeRequestFile(t, d, tc.runID, outsideRequestNow)

			d.runScheduledMaintenance()

			if len(f.gcCalls) != 0 {
				t.Errorf("gc calls = %v for an invalid run id", f.gcCalls)
			}
			res := readRequestResult(t, d)
			if res.Outcome != "failed" || !strings.Contains(res.Detail, "invalid run id") {
				t.Errorf("result = %+v, want a failed result naming the invalid run id", res)
			}
			if res.RunID != "" {
				t.Errorf("the untrusted run id was echoed into the result: %q", res.RunID)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("request still there: %v", err)
			}
			if strings.Contains(logs.String(), tc.runID) {
				t.Errorf("the untrusted run id reached the log:\n%s", logs.String())
			}
		})
	}
}

// Every way an answer can fail leaves an alarm in the log; a silent failure
// would read exactly like an answered request.
func TestMaintenanceRequestAnswerFailuresAreLogged(t *testing.T) {
	t.Parallel()

	t.Run("the cycle's result write", func(t *testing.T) {
		t.Parallel()
		d, _, logs := requestDaemonWithLogs(t, outsideRequestNow)
		blockResultPath(t, d)
		path := writeRequestFile(t, d, "run-unwritten", outsideRequestNow)

		requestTickAndCycle(t, d)

		if !strings.Contains(logs.String(), "cannot answer request for run run-unwritten") {
			t.Errorf("the failed result write was not logged:\n%s", logs.String())
		}
		if _, err := os.Stat(path); err != nil {
			t.Errorf("the request was removed although no result was written: %v", err)
		}
	})

	t.Run("a request outside a standby is answered retired", func(t *testing.T) {
		t.Parallel()
		d, _, logs := requestDaemonWithLogs(t, outsideRequestNow)
		blockResultPath(t, d)
		path := writeRequestFile(t, d, "run-retired", outsideRequestNow)

		d.runScheduledMaintenance()

		if !strings.Contains(logs.String(), "cannot answer request for run run-retired") {
			t.Errorf("the failed retired answer was not logged:\n%s", logs.String())
		}
		if _, err := os.Stat(path); err != nil {
			t.Errorf("the request was removed although no result was written: %v", err)
		}
	})

	t.Run("the standby answer", func(t *testing.T) {
		t.Parallel()
		d, _, logs := requestDaemonWithLogs(t, outsideRequestNow)
		standbyConditions[1].set(t, d, outsideRequestNow) // town ESTOP
		blockResultPath(t, d)
		path := writeRequestFile(t, d, "run-estop", outsideRequestNow)

		d.runScheduledMaintenance()

		if !strings.Contains(logs.String(), "cannot answer request for run run-estop") {
			t.Errorf("the failed standby answer was not logged:\n%s", logs.String())
		}
		if _, err := os.Stat(path); err != nil {
			t.Errorf("the request was removed although no result was written: %v", err)
		}
	})

	t.Run("the invalid run id answer", func(t *testing.T) {
		t.Parallel()
		d, _, logs := requestDaemonWithLogs(t, outsideRequestNow)
		blockResultPath(t, d)
		path := writeRequestFile(t, d, "run/1", outsideRequestNow)

		d.runScheduledMaintenance()

		if !strings.Contains(logs.String(), "cannot answer the request") {
			t.Errorf("the failed invalid-id answer was not logged:\n%s", logs.String())
		}
		if _, err := os.Stat(path); err != nil {
			t.Errorf("the unanswerable request was removed: %v", err)
		}
	})
}

// replacingRequestFiles reads a malformed request the first time and a valid
// request from another job every time after: the file was replaced between
// the tick's read and its removal. It records what was removed.
type replacingRequestFiles struct {
	reads   int
	removed []string
}

func (f *replacingRequestFiles) ReadFile(path string) ([]byte, error) {
	f.reads++
	if f.reads == 1 {
		return []byte("{not json"), nil
	}
	return json.Marshal(update.RequestFile{RunID: "run-newer", At: outsideRequestNow})
}
func (f *replacingRequestFiles) WriteFile(string, []byte, os.FileMode) error { return nil }
func (f *replacingRequestFiles) Remove(path string) error {
	f.removed = append(f.removed, path)
	return nil
}

// Dropping a malformed or invalid-id request re-reads the file first: a valid
// request another job wrote meanwhile is that job's work and is kept.
func TestMaintenanceRequestDropKeepsAReplacementRequest(t *testing.T) {
	t.Parallel()
	t.Run("malformed", func(t *testing.T) {
		t.Parallel()
		d, _ := gcTestDaemon(t)
		files := &replacingRequestFiles{reads: 1} // the tick already made its read
		d.dropMalformedRequest(files, t.TempDir(), errMalformedRequest)
		if len(files.removed) != 0 {
			t.Errorf("removed %v: a valid request had replaced the malformed one", files.removed)
		}
	})
	t.Run("invalid run id", func(t *testing.T) {
		t.Parallel()
		d, _ := gcTestDaemon(t)
		files := &replacingRequestFiles{reads: 1} // the tick already made its read
		d.answerInvalidRequest(files, t.TempDir(), errInvalidRunID)
		if len(files.removed) != 0 {
			t.Errorf("removed %v: a valid request had replaced the invalid one", files.removed)
		}
	})
}
