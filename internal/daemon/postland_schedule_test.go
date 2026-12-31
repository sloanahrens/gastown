package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/landworker"
)

// scheduleTestAPI answers the runs read, and every run's one job logs log.
type scheduleTestAPI struct {
	runs    []forgejo.ActionRun
	listErr error
	log     string
	logErr  error
	lists   int
}

func (a *scheduleTestAPI) ListRuns(context.Context, string, string, forgejo.RunFilter) (*forgejo.RunList, error) {
	a.lists++
	if a.listErr != nil {
		return nil, a.listErr
	}
	return &forgejo.RunList{TotalCount: len(a.runs), Runs: a.runs}, nil
}

func (a *scheduleTestAPI) ListRunJobs(_ context.Context, _, _ string, runID int64) ([]forgejo.ActionRunJob, error) {
	return []forgejo.ActionRunJob{{ID: runID, Name: "integration"}}, nil
}

func (a *scheduleTestAPI) JobLogs(context.Context, string, string, int64) (string, error) {
	return a.log, a.logErr
}

// scheduleRun is a run with the given id, status and trigger; "" is a push run.
func scheduleRun(id int64, status, trigger string) forgejo.ActionRun {
	return forgejo.ActionRun{ID: id, Status: status, Event: "push", TriggerEvent: trigger, CommitSHA: "c0ffee",
		HTMLURL: fmt.Sprintf("https://forgejo.test/gt/gastown/actions/runs/%d", id)}
}

// scheduleTestJudge is a rig's judge over a state file in t's temp directory,
// reading the clock *now.
func scheduleTestJudge(t *testing.T, bd landworker.RedMainBeads, now *time.Time) *postLandSchedule {
	return &postLandSchedule{rig: "gastown", owner: "gt", repo: "gastown", beads: bd,
		path: filepath.Join(t.TempDir(), "gastown+schedule.json"), now: func() time.Time { return *now },
		write: atomicfile.EnsureDirAndWriteJSON, logf: discardLogger.Printf}
}

// scheduleRedLog is a go test -json log whose one failed test follows its CI timestamp.
const scheduleRedLog = `2026-12-31T01:00:00.000Z {"Time":"2026-12-31T01:00:00Z","Action":"fail","Package":"example.com/beads/pkg","Test":"TestBoom"}
`

// TestPostLandScheduleJudgesEachRunOnce runs each row's reads against a fake
// runs API and a beads fake, and checks the beads filed and the run recorded.
func TestPostLandScheduleJudgesEachRunOnce(t *testing.T) {
	t.Parallel()
	failed := scheduleRun(10, forgejo.RunStatusFailure, "schedule")
	for _, tc := range []struct {
		name          string
		runs          []forgejo.ActionRun
		listErr       error
		log           string
		logErr        error
		state         string // the state file before the first read, "" for none
		writeErr      bool   // every write fails
		reads         int    // each one interval after the last
		wantFiled     int
		wantDetail    []string // substrings of the first filed bead's description
		wantRunID     int64    // recorded in the file, or held after a failed write
		wantReadError bool
		wantLoadErr   bool // the state file cannot be read after the reads
	}{
		{name: "successful run files nothing", runs: []forgejo.ActionRun{scheduleRun(10, forgejo.RunStatusSuccess, "schedule")}, reads: 1, wantRunID: 10},
		{name: "failed run files one bead naming the run and the test", runs: []forgejo.ActionRun{failed}, log: scheduleRedLog, reads: 1,
			wantFiled: 1, wantDetail: []string{failed.HTMLURL, "example.com/beads/pkg TestBoom"}, wantRunID: 10},
		{name: "same run id again files and comments nothing", runs: []forgejo.ActionRun{failed}, log: scheduleRedLog, reads: 2, wantFiled: 1, wantRunID: 10},
		{name: "waiting, running, blocked and push runs file nothing", log: scheduleRedLog, reads: 1,
			runs: []forgejo.ActionRun{scheduleRun(9, forgejo.RunStatusFailure, ""), scheduleRun(11, forgejo.RunStatusWaiting, "schedule"),
				scheduleRun(12, forgejo.RunStatusRunning, "schedule"), scheduleRun(13, forgejo.RunStatusBlocked, "schedule")}},
		{name: "canceled run files nothing", runs: []forgejo.ActionRun{scheduleRun(14, forgejo.RunStatusCancelled, "schedule")}, log: scheduleRedLog, reads: 1, wantRunID: 14},
		{name: "list error files nothing and records the error", runs: []forgejo.ActionRun{failed}, listErr: errors.New("forgejo returned 500"), reads: 1, wantReadError: true},
		{name: "unwritable state holds the run in memory", runs: []forgejo.ActionRun{failed}, log: scheduleRedLog, writeErr: true, reads: 2, wantFiled: 1, wantRunID: 10},
		{name: "log read error still files the finding", runs: []forgejo.ActionRun{failed}, logErr: errors.New("log gone"), reads: 1,
			wantFiled: 1, wantDetail: []string{"log could not be read", failed.HTMLURL}, wantRunID: 10},
		{name: "unreadable state judges nothing", runs: []forgejo.ActionRun{failed}, log: scheduleRedLog, state: "{not json", reads: 1, wantLoadErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bd := beadsfake.New()
			api := &scheduleTestAPI{runs: tc.runs, listErr: tc.listErr, log: tc.log, logErr: tc.logErr}
			now := time.Date(2026, 12, 31, 1, 0, 0, 0, time.UTC)
			j := scheduleTestJudge(t, bd, &now)
			if tc.writeErr {
				j.write = func(string, any) error { return errors.New("state directory is read-only") }
			}
			if tc.state != "" {
				if err := os.WriteFile(j.path, []byte(tc.state), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for range tc.reads {
				j.poll(context.Background(), api)
				now = now.Add(postLandScheduleInterval)
			}
			open, err := bd.List(beads.ListOptions{Status: "open", Label: landworker.LabelPostLandIntegrationRed, Priority: -1})
			if err != nil || len(open) != tc.wantFiled {
				t.Fatalf("open beads %d (err %v), want %d", len(open), err, tc.wantFiled)
			}
			for _, is := range open {
				if cs, err := bd.Comments(is.ID); err != nil || len(cs) != 0 {
					t.Errorf("bead %s has comments %v (err %v); a judged run files and comments nothing", is.ID, cs, err)
				}
			}
			for _, want := range tc.wantDetail {
				if len(open) == 0 || !strings.Contains(open[0].Description, want) {
					t.Errorf("bead description lacks %q", want)
				}
			}
			rec, err := j.load()
			if tc.wantLoadErr {
				if err == nil {
					t.Fatal("the state file reads, want its parse error")
				}
				return
			}
			if err != nil {
				t.Fatalf("reading the state: %v", err)
			}
			if rec.RunID != tc.wantRunID || (rec.ReadError != "") != tc.wantReadError {
				t.Errorf("recorded run %d read error %q, want run %d, read error set=%v", rec.RunID, rec.ReadError, tc.wantRunID, tc.wantReadError)
			}
		})
	}
}

// TestPostLandScheduleReadsAtMostOncePerInterval: a poll under an interval after
// the last read reads nothing, and the poll at the interval reads again.
func TestPostLandScheduleReadsAtMostOncePerInterval(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 1, 0, 0, 0, time.UTC)
	api := &scheduleTestAPI{}
	j := scheduleTestJudge(t, beadsfake.New(), &now)
	j.poll(context.Background(), api)
	now = now.Add(postLandScheduleInterval - time.Second)
	j.poll(context.Background(), api)
	now = now.Add(time.Second)
	j.poll(context.Background(), api)
	if api.lists != 2 {
		t.Fatalf("%d reads over two intervals, want 2", api.lists)
	}
}

// TestPostLandScheduleIsWiredIntoTheRigWorker: the gastown landing worker
// carries the scheduled poll, built as the integration wiring test builds it.
func TestPostLandScheduleIsWiredIntoTheRigWorker(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	rigPath := promoteRigConfig(t, townRoot, "gastown", filepath.Join(t.TempDir(), "promote-gastown.key"))
	writeRigsJSON(t, townRoot, []string{"gastown"})
	postLandIntegrationSettingsTestWrite(t, rigPath, `{"type":"rig-settings","version":1,"merge_queue":{"post_land_integration_status_context":"ci / integration (push)"}}`)
	w, err := newForgejoPromoteDaemon(t, townRoot, "").newRigLandingWorker("gastown")
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}
	if w.ScheduledPoll == nil {
		t.Fatal("the built worker carries no scheduled poll, so no scheduled run is judged")
	}
}
