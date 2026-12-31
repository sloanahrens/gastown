package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/forgejo"
)

// The tests drive the watch with a fake Forgejo: the API's own answers matter
// to the watch, so the fake is the seam and no test opens a socket (except
// TestDeployWatch_TokenNeverReachesTheAlert, whose transport answers in
// process).

var deployTestNow = time.Date(2026, 10, 15, 18, 0, 0, 0, time.UTC)

const (
	deployTestOwner   = "acme"
	deployTestName    = "fractals-nextjs"
	deployTestRepo    = deployTestOwner + "/" + deployTestName
	deployTestAPIBase = "http://forgejo.test/api/v1"
)

// fakeDeployForgejo is one repository's runs and jobs, as the API answers.
type fakeDeployForgejo struct {
	runs       []forgejo.ActionRun
	jobs       map[int64][]forgejo.ActionRunJob
	listErr    error
	listErrFor map[string]error
	jobErr     error
	lists      int
	pages      []int
	filters    []forgejo.RunFilter

	logs     map[int64]string
	logErr   error
	logBytes []int64
}

// ListRuns answers a page of the runs matching filter, newest first, and like
// the API filters by workflow id and status before paging.
func (f *fakeDeployForgejo) ListRuns(_ context.Context, _, _ string, filter forgejo.RunFilter) (*forgejo.RunList, error) {
	f.lists++
	f.pages = append(f.pages, filter.Page)
	f.filters = append(f.filters, filter)
	if f.listErr != nil {
		return nil, f.listErr
	}
	if err := f.listErrFor[filter.WorkflowID]; err != nil {
		return nil, err
	}
	runs := f.filteredRuns(filter)
	if filter.Limit <= 0 {
		return &forgejo.RunList{TotalCount: len(runs), Runs: runs}, nil
	}
	start := max(filter.Page-1, 0) * filter.Limit
	if start >= len(runs) {
		return &forgejo.RunList{TotalCount: len(runs)}, nil
	}
	return &forgejo.RunList{
		TotalCount: len(runs),
		Runs:       runs[start:min(start+filter.Limit, len(runs))],
	}, nil
}

// filteredRuns is the runs the API's workflow_id and status filters select;
// workflow_id matches on the workflow's path, so a base name answers too.
func (f *fakeDeployForgejo) filteredRuns(filter forgejo.RunFilter) []forgejo.ActionRun {
	out := make([]forgejo.ActionRun, 0, len(f.runs))
	for _, run := range f.runs {
		if filter.WorkflowID != "" && workflowFileBase(run.WorkflowID) != workflowFileBase(filter.WorkflowID) {
			continue
		}
		if len(filter.Status) > 0 && !slices.Contains(filter.Status, run.Status) {
			continue
		}
		out = append(out, run)
	}
	return out
}

// pagesFor is the page numbers listed for one workflow, in call order.
func (f *fakeDeployForgejo) pagesFor(workflow string) []int {
	var pages []int
	for i, filter := range f.filters {
		if filter.WorkflowID == workflow {
			pages = append(pages, f.pages[i])
		}
	}
	return pages
}

func (f *fakeDeployForgejo) ListRunJobs(_ context.Context, _, _ string, runID int64) ([]forgejo.ActionRunJob, error) {
	if f.jobErr != nil {
		return nil, f.jobErr
	}
	return f.jobs[runID], nil
}

func (f *fakeDeployForgejo) JobLogsTail(_ context.Context, _, _ string, jobID, maxBytes int64) (string, error) {
	f.logBytes = append(f.logBytes, maxBytes)
	if f.logErr != nil {
		return "", f.logErr
	}
	return f.logs[jobID], nil
}

// deployRecorder records what one watch did, and can fail a raise or a clear so
// a test can pin what the watch retries.
type deployRecorder struct {
	mu       sync.Mutex
	raised   []deployRaise
	cleared  []deployClear
	raiseErr error
	clearErr error
}

type deployRaise struct{ Severity, Key, Message string }
type deployClear struct{ Key, Reason string }

func (r *deployRecorder) raise(severity, key, message string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.raiseErr != nil {
		return r.raiseErr
	}
	r.raised = append(r.raised, deployRaise{severity, key, message})
	return nil
}

func (r *deployRecorder) clear(key, reason string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.clearErr != nil {
		return r.clearErr
	}
	r.cleared = append(r.cleared, deployClear{key, reason})
	return nil
}

func (r *deployRecorder) raisedAlerts() []deployRaise {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]deployRaise(nil), r.raised...)
}

func (r *deployRecorder) clearedAlerts() []deployClear {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]deployClear(nil), r.cleared...)
}

// newTestDeployWatch builds a watch over api for one repository, with the
// recorder wired to every seam and the state file under a temp dir.
func newTestDeployWatch(t *testing.T, api deployRunAPI) (*deployWatch, *deployRecorder) {
	t.Helper()
	rec := &deployRecorder{}
	w := newDeployWatch()
	w.API = func(string) (deployRunAPI, error) { return api, nil }
	w.Repos = func() []deployRepo {
		return []deployRepo{{Rig: "fractals", Owner: deployTestOwner, Name: deployTestName, APIBase: deployTestAPIBase}}
	}
	w.Raise = rec.raise
	w.Clear = rec.clear
	w.State = filepath.Join(t.TempDir(), deployWatchStateFile)
	w.Now = func() time.Time { return deployTestNow }
	return w, rec
}

// seedDeployState gives the watch the state file a daemon that has run before
// leaves, so it is not the watch whose state file was never written: that one
// clears an unknown key once, which its own test pins (clearIfOpen).
func seedDeployState(t *testing.T, w *deployWatch) {
	t.Helper()
	if err := os.WriteFile(w.State, []byte("{}"), 0o600); err != nil {
		t.Fatalf("seeding the state file: %v", err)
	}
}

// deployTestRun is one run of the fake repository's history.
func deployTestRun(id int64, workflow, ref, status string, created time.Time, title string) forgejo.ActionRun {
	return forgejo.ActionRun{
		ID:         id,
		WorkflowID: ".forgejo/workflows/" + workflow,
		Status:     status,
		PrettyRef:  ref,
		Title:      title,
		Created:    created.Format(time.RFC3339),
		HTMLURL:    fmt.Sprintf("http://forgejo.test/%s/actions/runs/%d", deployTestRepo, id),
	}
}

// failingJob is one job of a run, in the state the API reports.
func deployTestJob(runID int64, name, status string) forgejo.ActionRunJob {
	return forgejo.ActionRunJob{ID: runID * 10, RunID: runID, Name: name, Status: status}
}

func TestDeployWatch_StagingFailureOnMainRaisesOneMediumAlert(t *testing.T) {
	t.Parallel()
	run := deployTestRun(1153, deployWorkflowStaging, "main", deployRunFailed, deployTestNow.Add(-time.Hour), "fix: guard the retry (gt-abc)")
	api := &fakeDeployForgejo{
		runs: []forgejo.ActionRun{run},
		jobs: map[int64][]forgejo.ActionRunJob{1153: {deployTestJob(1153, "staging-integration", deployRunFailed)}},
	}
	w, rec := newTestDeployWatch(t, api)

	w.poll(context.Background())

	raised := rec.raisedAlerts()
	if len(raised) != 1 {
		t.Fatalf("raised = %+v, want one escalation", raised)
	}
	got := raised[0]
	if got.Key != "deploy-failed:"+deployTestRepo+":"+deployWorkflowStaging {
		t.Errorf("key = %q, want deploy-failed:%s:%s", got.Key, deployTestRepo, deployWorkflowStaging)
	}
	if got.Severity != config.SeverityMedium {
		t.Errorf("severity = %q, want %q", got.Severity, config.SeverityMedium)
	}
	for _, want := range []string{
		deployTestRepo, deployWorkflowStaging, "run 1153", "main",
		"fix: guard the retry (gt-abc)", "staging-integration",
		"http://forgejo.test/" + deployTestRepo + "/actions/runs/1153",
	} {
		if !strings.Contains(got.Message, want) {
			t.Errorf("message %q does not name %q", got.Message, want)
		}
	}
	if len(api.filters) != len(deployWorkflows) {
		t.Fatalf("list calls = %d, want one per followed workflow", len(api.filters))
	}
	wantStatuses := []string{deployRunSucceeded, deployRunFailed, deployRunCancelled}
	for i, filter := range api.filters {
		if filter.WorkflowID != deployWorkflows[i].File || !slices.Equal(filter.Status, wantStatuses) || filter.Limit != 10 {
			t.Errorf("list %d = %+v, want workflow %q, statuses %v and limit 10", i, filter, deployWorkflows[i].File, wantStatuses)
		}
	}
}

func TestDeployWatch_TheSameFailureRaisesNothingNew(t *testing.T) {
	t.Parallel()
	run := deployTestRun(1153, deployWorkflowStaging, "main", deployRunFailed, deployTestNow.Add(-time.Hour), "fix: guard the retry")
	api := &fakeDeployForgejo{runs: []forgejo.ActionRun{run}}
	w, rec := newTestDeployWatch(t, api)

	w.poll(context.Background())
	w.poll(context.Background())
	w.poll(context.Background())

	if raised := rec.raisedAlerts(); len(raised) != 1 {
		t.Errorf("raised = %+v, want the one escalation the first poll filed", raised)
	}
}

func TestDeployWatch_ALaterGreenRunClearsTheEscalation(t *testing.T) {
	t.Parallel()
	failed := deployTestRun(1153, deployWorkflowStaging, "main", deployRunFailed, deployTestNow.Add(-time.Hour), "fix: guard the retry")
	green := deployTestRun(1154, deployWorkflowStaging, "main", deployRunSucceeded, deployTestNow.Add(-time.Minute), "fix: guard the retry")
	api := &fakeDeployForgejo{runs: []forgejo.ActionRun{failed}}
	w, rec := newTestDeployWatch(t, api)

	w.poll(context.Background())

	api.runs = []forgejo.ActionRun{failed, green}
	w.poll(context.Background())

	cleared := rec.clearedAlerts()
	if len(cleared) != 1 {
		t.Fatalf("cleared = %+v, want the one alert the failure raised", cleared)
	}
	if want := "deploy-failed:" + deployTestRepo + ":" + deployWorkflowStaging; cleared[0].Key != want {
		t.Errorf("cleared key = %q, want %q", cleared[0].Key, want)
	}
	if !strings.Contains(cleared[0].Reason, "1154") {
		t.Errorf("clear reason = %q, want the run that cleared it", cleared[0].Reason)
	}
	if failures := w.failures(); len(failures) != 0 {
		t.Errorf("failures = %+v, want none once the deploy is green", failures)
	}

	// A failure after the green run is a new alert: the escalation was closed.
	again := deployTestRun(1155, deployWorkflowStaging, "main", deployRunFailed, deployTestNow.Add(-time.Second), "fix: another try")
	api.runs = []forgejo.ActionRun{failed, green, again}
	w.poll(context.Background())

	if raised := rec.raisedAlerts(); len(raised) != 2 {
		t.Errorf("raised = %+v, want a second escalation for the run that failed after the green one", raised)
	}
}

// TestDeployWatch_FlightCheck: a red run names the log's staging commit, a
// green one clears it, and an unreadable or unhelpful log says unknown.
func TestDeployWatch_FlightCheck(t *testing.T) {
	t.Parallel()
	failed := deployTestRun(1160, deployWorkflowFlightCheck, "main", deployRunFailed, deployTestNow.Add(-time.Hour), "chore: deploy")
	green := deployTestRun(1161, deployWorkflowFlightCheck, "main", deployRunSucceeded, deployTestNow.Add(-time.Minute), "chore: deploy")
	api := &fakeDeployForgejo{
		runs: []forgejo.ActionRun{failed},
		jobs: map[int64][]forgejo.ActionRunJob{1160: {deployTestJob(1160, "flight-check", deployRunFailed)}},
		logs: map[int64]string{11600: "flight-check: staging serves deadbeef1\nrepo text\nflight-check: staging serves cafebabe\n"},
	}
	w, rec := newTestDeployWatch(t, api)
	w.poll(context.Background())
	raised := rec.raisedAlerts()
	if len(raised) != 1 || raised[0].Severity != config.SeverityMedium || raised[0].Key != "deploy-failed:"+deployTestRepo+":"+deployWorkflowFlightCheck {
		t.Fatalf("raised = %+v, want one medium alert for %s", raised, deployWorkflowFlightCheck)
	}
	if !strings.Contains(raised[0].Message, "staging cafebabe") || strings.Contains(raised[0].Message, "repo text") {
		t.Errorf("message %q, want the last staging commit and no other log text", raised[0].Message)
	}
	if fails := w.failures(); len(fails) != 1 || !strings.Contains(fails[0].Summary, "staging cafebabe") {
		t.Errorf("failures = %+v, want the item naming staging cafebabe", fails)
	}
	if len(api.logBytes) != 1 || api.logBytes[0] != 64*1024 {
		t.Errorf("log tails = %v, want one at 64 KiB", api.logBytes)
	}
	api.runs = []forgejo.ActionRun{failed, green}
	w.poll(context.Background())
	if cleared := rec.clearedAlerts(); len(cleared) != 1 || cleared[0].Key != raised[0].Key || len(w.failures()) != 0 {
		t.Errorf("cleared = %+v, failures = %+v; want the green run to clear the alert", cleared, w.failures())
	}

	cases := []struct {
		name, log, status string
		logErr            error
		apiErr            bool
	}{
		{"log unreadable", "", deployRunFailed, fmt.Errorf("connection refused"), false},
		{"no staging line", "all green\n", deployRunFailed, nil, false},
		{"commit too short", "flight-check: staging serves abc123\n", deployRunFailed, nil, false},
		{"commit too long", "flight-check: staging serves " + strings.Repeat("a", 41) + "\n", deployRunFailed, nil, false},
		{"commit followed by a letter", "flight-check: staging serves deadbeefg\n", deployRunFailed, nil, false},
		{"no failed job", "", deployRunSucceeded, nil, false},
		{"no client for the log read", "", deployRunFailed, nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := deployTestRun(1170, deployWorkflowFlightCheck, "main", deployRunFailed, deployTestNow.Add(-time.Hour), "chore: deploy")
			api := &fakeDeployForgejo{
				runs:   []forgejo.ActionRun{run},
				jobs:   map[int64][]forgejo.ActionRunJob{1170: {deployTestJob(1170, "flight-check", tc.status)}},
				logs:   map[int64]string{11700: tc.log},
				logErr: tc.logErr,
			}
			w, rec := newTestDeployWatch(t, api)
			if tc.apiErr {
				calls := 0
				w.API = func(string) (deployRunAPI, error) {
					calls++
					if calls > 2 {
						return nil, fmt.Errorf("no client")
					}
					return api, nil
				}
			}
			w.poll(context.Background())
			raised := rec.raisedAlerts()
			if len(raised) != 1 || raised[0].Severity != config.SeverityMedium {
				t.Fatalf("raised = %+v, want one medium alert", raised)
			}
			fails := w.failures()
			if !strings.Contains(raised[0].Message, "staging unknown") || len(fails) != 1 || !strings.Contains(fails[0].Summary, "staging unknown") {
				t.Errorf("message = %q, failures = %+v; want staging unknown", raised[0].Message, fails)
			}
		})
	}
}

func TestDeployWatch_LandRefsAndOldRunsAreNotDeploys(t *testing.T) {
	t.Parallel()
	api := &fakeDeployForgejo{runs: []forgejo.ActionRun{
		// A candidate branch: the land/* gate covers it, not this watch.
		deployTestRun(1, deployWorkflowStaging, "land/gt-abc", deployRunFailed, deployTestNow.Add(-time.Hour), "candidate"),
		// A release workflow on main: not a deploy this watch follows.
		deployTestRun(2, deployWorkflowDeploy, "main", deployRunFailed, deployTestNow.Add(-time.Hour), "deploy main"),
		// A feature branch named like a tag.
		deployTestRun(3, deployWorkflowDeploy, "verify", deployRunFailed, deployTestNow.Add(-time.Hour), "verify"),
		// A staging failure older than the window.
		deployTestRun(4, deployWorkflowStaging, "main", deployRunFailed, deployTestNow.Add(-48*time.Hour), "old"),
		// A workflow the watch does not follow at all.
		deployTestRun(5, "gate.yml", "main", deployRunFailed, deployTestNow.Add(-time.Hour), "gate"),
	}}
	w, rec := newTestDeployWatch(t, api)

	w.poll(context.Background())

	if raised := rec.raisedAlerts(); len(raised) != 0 {
		t.Errorf("raised = %+v, want none: land/*, a deploy on main, a 48h-old run and gate.yml are not deploys", raised)
	}
	if failures := w.failures(); len(failures) != 0 {
		t.Errorf("failures = %+v, want an empty picture", failures)
	}
}

func TestDeployWatch_HealthAlertsOncePerEnvironment(t *testing.T) {
	t.Parallel()
	prod := deployTestRun(9, deployWorkflowHealth, "v0.1.3", deployRunFailed, deployTestNow.Add(-time.Minute), "release smoke")
	staging := deployTestRun(8, deployWorkflowHealth, "main", deployRunFailed, deployTestNow.Add(-2*time.Minute), "staging check")
	api := &fakeDeployForgejo{
		runs: []forgejo.ActionRun{prod, staging},
		jobs: map[int64][]forgejo.ActionRunJob{
			9: {deployTestJob(9, "smoke-runners", deployRunSucceeded), deployTestJob(9, deployHealthProdJob, deployRunFailed)},
			8: {deployTestJob(8, "staging-integration", deployRunFailed)},
		},
	}
	w, rec := newTestDeployWatch(t, api)

	w.poll(context.Background())

	raised := rec.raisedAlerts()
	if len(raised) != 2 {
		t.Fatalf("raised = %+v, want one per environment: the released artifact and the staging check", raised)
	}
	byKey := map[string]deployRaise{}
	for _, r := range raised {
		byKey[r.Key] = r
	}
	prodKey := "deploy-failed:" + deployTestRepo + ":" + deployWorkflowHealth + ":" + deployRefTag
	stagingKey := "deploy-failed:" + deployTestRepo + ":" + deployWorkflowHealth + ":" + deployRefMain
	if byKey[prodKey].Severity != config.SeverityHigh {
		t.Errorf("the release tag alert = %+v, want %q for a failed %s", byKey[prodKey], config.SeverityHigh, deployHealthProdJob)
	}
	if byKey[stagingKey].Severity != config.SeverityMedium {
		t.Errorf("the main alert = %+v, want %q for the staging check", byKey[stagingKey], config.SeverityMedium)
	}
	if !strings.Contains(byKey[prodKey].Message, deployHealthProdJob) {
		t.Errorf("message %q does not name the failing job", byKey[prodKey].Message)
	}
}

// TestDeployWatch_AGreenHealthRunOnlyClearsItsOwnEnvironment: the staging
// check and the released artifact are one workflow and two deploys, so a green
// run of either is no answer about the other.
func TestDeployWatch_AGreenHealthRunOnlyClearsItsOwnEnvironment(t *testing.T) {
	t.Parallel()
	prod := deployTestRun(9, deployWorkflowHealth, "v0.1.3", deployRunFailed, deployTestNow.Add(-time.Hour), "release smoke")
	greenStaging := deployTestRun(10, deployWorkflowHealth, "main", deployRunSucceeded, deployTestNow.Add(-time.Minute), "staging check")
	api := &fakeDeployForgejo{runs: []forgejo.ActionRun{prod}}
	w, rec := newTestDeployWatch(t, api)
	seedDeployState(t, w)

	w.poll(context.Background())

	api.runs = []forgejo.ActionRun{prod, greenStaging}
	w.poll(context.Background())

	if cleared := rec.clearedAlerts(); len(cleared) != 0 {
		t.Errorf("cleared = %+v, want nothing: a green staging check says nothing about the released artifact", cleared)
	}
	if failures := w.failures(); len(failures) != 1 {
		t.Errorf("failures = %+v, want the prod failure still standing", failures)
	}

	greenProd := deployTestRun(11, deployWorkflowHealth, "v0.1.4", deployRunSucceeded, deployTestNow.Add(-time.Second), "release smoke")
	api.runs = []forgejo.ActionRun{prod, greenStaging, greenProd}
	w.poll(context.Background())

	cleared := rec.clearedAlerts()
	if len(cleared) != 1 {
		t.Fatalf("cleared = %+v, want the green release smoke to close it", cleared)
	}
	if want := "deploy-failed:" + deployTestRepo + ":" + deployWorkflowHealth + ":" + deployRefTag; cleared[0].Key != want {
		t.Errorf("cleared key = %q, want %q", cleared[0].Key, want)
	}
}

// TestDeployWatch_SeverityDoesNotDependOnTheJobsRead: the jobs call is
// best-effort, so the level of the alarm is decided by the workflow and the
// ref class alone — a read that fails cannot quietly downgrade a release — and
// a job name can only raise it.
func TestDeployWatch_SeverityDoesNotDependOnTheJobsRead(t *testing.T) {
	t.Parallel()
	prod := deployTestRun(9, deployWorkflowHealth, "v0.1.3", deployRunFailed, deployTestNow.Add(-time.Minute), "release smoke")
	api := &fakeDeployForgejo{runs: []forgejo.ActionRun{prod}, jobErr: fmt.Errorf("dial tcp: connection refused")}
	w, rec := newTestDeployWatch(t, api)

	w.poll(context.Background())

	raised := rec.raisedAlerts()
	if len(raised) != 1 || raised[0].Severity != config.SeverityHigh {
		t.Fatalf("raised = %+v, want one high escalation even with the jobs unreadable", raised)
	}
	if strings.Contains(raised[0].Message, "first failing job") {
		t.Errorf("message %q names a job the watch could not read", raised[0].Message)
	}

	// A staging check whose job list names no prod smoke stays medium.
	staging := deployTestRun(8, deployWorkflowHealth, "main", deployRunFailed, deployTestNow.Add(-time.Minute), "staging check")
	api.runs = []forgejo.ActionRun{staging}
	api.jobErr = nil
	api.jobs = map[int64][]forgejo.ActionRunJob{8: {deployTestJob(8, "staging-integration", deployRunFailed)}}
	api.listErr = nil
	w2, rec2 := newTestDeployWatch(t, api)
	w2.poll(context.Background())
	second := rec2.raisedAlerts()
	if len(second) != 1 || second[0].Severity != config.SeverityMedium {
		t.Fatalf("raised = %+v, want one medium escalation for the staging check", second)
	}
}

// TestDeployWatch_AReRaiseCorrectsTheSeverity: a run whose job list names a
// prod smoke after a poll that could not read the jobs is raised again, at the
// higher severity, so the bead the key names holds the reading that holds.
func TestDeployWatch_AReRaiseCorrectsTheSeverity(t *testing.T) {
	t.Parallel()
	run := deployTestRun(9, deployWorkflowHealth, "main", deployRunFailed, deployTestNow.Add(-time.Minute), "release smoke")
	api := &fakeDeployForgejo{runs: []forgejo.ActionRun{run}, jobErr: fmt.Errorf("dial tcp: connection refused")}
	w, rec := newTestDeployWatch(t, api)

	w.poll(context.Background())
	if raised := rec.raisedAlerts(); len(raised) != 1 || raised[0].Severity != config.SeverityMedium {
		t.Fatalf("raised = %+v, want a medium escalation: the class is a staging check and the jobs are unread", raised)
	}

	api.jobErr = nil
	api.jobs = map[int64][]forgejo.ActionRunJob{9: {deployTestJob(9, deployHealthProdJob, deployRunFailed)}}
	w.poll(context.Background())

	raised := rec.raisedAlerts()
	if len(raised) != 2 {
		t.Fatalf("raised = %+v, want the corrected re-raise", raised)
	}
	if raised[1].Severity != config.SeverityHigh {
		t.Errorf("re-raise severity = %q, want %q", raised[1].Severity, config.SeverityHigh)
	}
	if raised[1].Key != raised[0].Key {
		t.Errorf("re-raise key = %q, want the key already open, %q", raised[1].Key, raised[0].Key)
	}
}

// TestDeployWatch_AnOpenAlertKeepsItsItemWhenTheRunAgesOut: the run scrolls off
// the list a day after it failed and the escalation outlives it, so the
// dashboard item has to outlive the run with it.
func TestDeployWatch_AnOpenAlertKeepsItsItemWhenTheRunAgesOut(t *testing.T) {
	t.Parallel()
	run := deployTestRun(1153, deployWorkflowStaging, "main", deployRunFailed, deployTestNow.Add(-time.Hour), "fix: guard the retry")
	api := &fakeDeployForgejo{runs: []forgejo.ActionRun{run}}
	w, rec := newTestDeployWatch(t, api)
	now := deployTestNow
	w.Now = func() time.Time { return now }

	w.poll(context.Background())
	first := w.failures()
	if len(first) != 1 {
		t.Fatalf("failures = %+v, want the failure that was just raised", first)
	}

	// The same run, a day and a half later: outside the window the watch
	// reads, so no verdict covers it any more.
	now = deployTestNow.Add(36 * time.Hour)
	w.poll(context.Background())

	if raised := rec.raisedAlerts(); len(raised) != 1 {
		t.Errorf("raised = %+v, want nothing new for a run already escalated", raised)
	}
	if cleared := rec.clearedAlerts(); len(cleared) != 0 {
		t.Errorf("cleared = %+v, want nothing: aging out is not a green run", cleared)
	}
	held := w.failures()
	if len(held) != 1 {
		t.Fatalf("failures = %+v, want the open alert's item kept", held)
	}
	if held[0].Key != first[0].Key || held[0].RunID != first[0].RunID ||
		held[0].Severity != first[0].Severity || held[0].Summary != first[0].Summary {
		t.Errorf("item = %+v, want the one the alert was raised with: %+v", held[0], first[0])
	}

	// And the state file carries it, so a restarted daemon still shows it.
	next, _ := newTestDeployWatch(t, api)
	next.State, next.Now = w.State, func() time.Time { return now }
	next.poll(context.Background())
	if got := next.failures(); len(got) != 1 {
		t.Errorf("failures after a restart = %+v, want the open alert's item", got)
	}
}

// TestDeployWatch_A404IsSaidOutLoudAndKeepsThePicture pins the two answers a
// read can give on a repository the rig's own config names: a 404 raises and
// clears nothing — a repository that cannot be read is not a green deploy —
// and it is logged once, because a viewer that cannot read a configured
// repository is a watch that sees nothing.
func TestDeployWatch_A404IsSaidOutLoudAndKeepsThePicture(t *testing.T) {
	t.Parallel()
	run := deployTestRun(1153, deployWorkflowStaging, "main", deployRunFailed, deployTestNow.Add(-time.Hour), "fix: guard the retry")
	api := &fakeDeployForgejo{runs: []forgejo.ActionRun{run}}
	w, rec := newTestDeployWatch(t, api)
	var logged []string
	w.Logf = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	w.poll(context.Background())
	if raised := rec.raisedAlerts(); len(raised) != 1 {
		t.Fatalf("raised = %+v, want the one escalation for the failed run", raised)
	}

	api.listErr = &forgejo.APIError{Method: "GET", Path: "/repos", StatusCode: 404, Body: "not found"}
	logged = nil
	w.poll(context.Background())

	if raised := rec.raisedAlerts(); len(raised) != 1 {
		t.Errorf("raised = %+v, want no second escalation from a repository that answered nothing", raised)
	}
	if cleared := rec.clearedAlerts(); len(cleared) != 0 {
		t.Errorf("cleared = %+v, want no clear from a repository that answered nothing", cleared)
	}
	if failures := w.failures(); len(failures) != 1 {
		t.Errorf("failures = %+v, want the last picture kept", failures)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "404") {
		t.Errorf("log = %v, want one line naming the 404", logged)
	}

	// The same answer is not news again, and one poll is not yet a blind watch:
	// the escalation for reads that keep failing is blindRead's, at the third
	// poll in a row.
	w.poll(context.Background())
	if len(logged) != 1 {
		t.Errorf("log = %v, want the one line, not one per poll", logged)
	}
	if raised := rec.raisedAlerts(); len(raised) != 1 {
		t.Errorf("raised = %+v, want the failed run's escalation alone", raised)
	}
}

// TestDeployWatch_ReadsThatKeepFailingAreEscalatedAndClearedByARead: a
// repository that always answers nothing holds the picture of its last good
// poll, which looks like a green deploy. One failed poll is a Forgejo restart;
// a run of them is escalated, low, under its own key, and the first poll that
// reads the repository again closes it.
func TestDeployWatch_ReadsThatKeepFailingAreEscalatedAndClearedByARead(t *testing.T) {
	t.Parallel()
	api := &fakeDeployForgejo{listErr: &forgejo.APIError{Method: "GET", Path: "/repos", StatusCode: 404, Body: "not found"}}
	w, rec := newTestDeployWatch(t, api)
	w.Logf = func(string, ...any) {}
	wantKey := deployWatchBrokenKeyPrefix + "fractals"

	for poll := 1; poll < deployWatchBlindPolls; poll++ {
		w.poll(context.Background())
		if raised := rec.raisedAlerts(); len(raised) != 0 {
			t.Fatalf("raised after %d blind poll(s) = %+v, want nothing before the %dth", poll, raised, deployWatchBlindPolls)
		}
	}
	w.poll(context.Background())

	raised := rec.raisedAlerts()
	if len(raised) != 1 {
		t.Fatalf("raised = %+v, want the blind escalation at %d polls in a row", raised, deployWatchBlindPolls)
	}
	if raised[0].Key != wantKey {
		t.Errorf("key = %q, want %q", raised[0].Key, wantKey)
	}
	if raised[0].Severity != config.SeverityLow {
		t.Errorf("severity = %q, want %q", raised[0].Severity, config.SeverityLow)
	}
	for _, want := range []string{deployTestRepo, fmt.Sprint(deployWatchBlindPolls)} {
		if !strings.Contains(raised[0].Message, want) {
			t.Errorf("message %q does not name %q", raised[0].Message, want)
		}
	}

	// A watch that stays blind says so once: the escalation is open under this
	// key, and a repeat would file nothing a reader does not have.
	w.poll(context.Background())
	if again := rec.raisedAlerts(); len(again) != 1 {
		t.Errorf("raised = %+v, want no second escalation while the watch is still blind to this rig", again)
	}

	api.listErr = nil
	w.poll(context.Background())

	cleared := rec.clearedAlerts()
	if len(cleared) != 1 {
		t.Fatalf("cleared = %+v, want the blind escalation closed by a poll that read the repository", cleared)
	}
	if cleared[0].Key != wantKey {
		t.Errorf("cleared key = %q, want %q", cleared[0].Key, wantKey)
	}

	// Blindness after a clear is a new episode: the alert was closed, so it is
	// raised again rather than left at the state of the poll that read once.
	api.listErr = &forgejo.APIError{Method: "GET", Path: "/repos", StatusCode: 404, Body: "not found"}
	for range deployWatchBlindPolls {
		w.poll(context.Background())
	}
	if raised := rec.raisedAlerts(); len(raised) != 2 {
		t.Errorf("raised = %+v, want a second escalation for the second blind spell", raised)
	}
}

// TestDeployWatch_ABlindClearThatDidNotLandIsRetried: the escalation is the
// point, so a clear that did not land leaves the alert open and the next read
// tries again, while the blindness the open alert already reports raises no
// second one.
func TestDeployWatch_ABlindClearThatDidNotLandIsRetried(t *testing.T) {
	t.Parallel()
	notFound := &forgejo.APIError{Method: "GET", Path: "/repos", StatusCode: 404, Body: "not found"}
	api := &fakeDeployForgejo{listErr: notFound}
	w, rec := newTestDeployWatch(t, api)
	w.Logf = func(string, ...any) {}

	for range deployWatchBlindPolls {
		w.poll(context.Background())
	}
	if raised := rec.raisedAlerts(); len(raised) != 1 {
		t.Fatalf("raised = %+v, want the blind escalation first", raised)
	}

	rec.mu.Lock()
	rec.clearErr = fmt.Errorf("gt escalate clear: exit 1")
	rec.mu.Unlock()
	api.listErr = nil
	w.poll(context.Background())

	if cleared := rec.clearedAlerts(); len(cleared) != 0 {
		t.Fatalf("cleared = %+v, want the dropped clear recorded nowhere", cleared)
	}

	// Blind again before the retry landed: the alert is still open, so this is
	// not a new blindness to escalate.
	api.listErr = notFound
	w.poll(context.Background())
	if raised := rec.raisedAlerts(); len(raised) != 1 {
		t.Errorf("raised = %+v, want the one escalation the open alert already carries", raised)
	}

	rec.mu.Lock()
	rec.clearErr = nil
	rec.mu.Unlock()
	api.listErr = nil
	w.poll(context.Background())

	cleared := rec.clearedAlerts()
	if len(cleared) != 1 {
		t.Fatalf("cleared = %+v, want the retry that landed", cleared)
	}
	if want := deployWatchBrokenKeyPrefix + "fractals"; cleared[0].Key != want {
		t.Errorf("cleared key = %q, want %q", cleared[0].Key, want)
	}
}

// TestDeployWatch_ABlindAlertSurvivesARestart: the blind escalation outlives
// the daemon that raised it. The read comes back while no watch remembers
// raising it, so the bead it left open has to be closed by the watch that
// reads the rig again — nothing else closes that key, and an open bead says
// the rig's deploys go unseen.
func TestDeployWatch_ABlindAlertSurvivesARestart(t *testing.T) {
	t.Parallel()
	wantKey := deployWatchBrokenKeyPrefix + "fractals"
	api := &fakeDeployForgejo{listErr: &forgejo.APIError{Method: "GET", Path: "/repos", StatusCode: 404, Body: "not found"}}
	w, rec := newTestDeployWatch(t, api)
	w.Logf = func(string, ...any) {}

	for range deployWatchBlindPolls {
		w.poll(context.Background())
	}
	if raised := rec.raisedAlerts(); len(raised) != 1 || raised[0].Key != wantKey {
		t.Fatalf("raised = %+v, want the blind escalation for %s first", raised, wantKey)
	}

	// The daemon restarts, and this time the repository answers.
	api.listErr = nil
	next, nextRec := newTestDeployWatch(t, api)
	next.State = w.State
	next.Logf = func(string, ...any) {}
	next.poll(context.Background())

	cleared := nextRec.clearedAlerts()
	if len(cleared) != 1 {
		t.Fatalf("cleared = %+v, want the escalation a previous daemon raised closed by the read that came back", cleared)
	}
	if cleared[0].Key != wantKey {
		t.Errorf("cleared key = %q, want %q", cleared[0].Key, wantKey)
	}

	// And the key is done with: the next poll of the same rig finds nothing
	// left to close.
	next.poll(context.Background())
	if again := nextRec.clearedAlerts(); len(again) != 1 {
		t.Errorf("cleared = %+v, want the one clear, not one per poll", again)
	}
}

// TestDeployWatch_TwoBlindRigsAreTwoLogLines: the log is deduplicated per key,
// and the key is the rig: one remembered message let the rig that logged last
// stand for every other one, so two repositories answering nothing, or one
// repository failing while another warns, went unmentioned.
func TestDeployWatch_TwoBlindRigsAreTwoLogLines(t *testing.T) {
	t.Parallel()
	apiErr := &forgejo.APIError{Method: "GET", Path: "/repos", StatusCode: 404, Body: "not found"}
	one := &fakeDeployForgejo{listErr: apiErr}
	two := &fakeDeployForgejo{listErr: apiErr}
	byBase := map[string]deployRunAPI{"http://one.test/api/v1": one, "http://two.test/api/v1": two}
	w, _ := newTestDeployWatch(t, one)
	w.API = func(base string) (deployRunAPI, error) { return byBase[base], nil }
	w.Repos = func() []deployRepo {
		return []deployRepo{
			{Rig: "one", Owner: deployTestOwner, Name: deployTestName, APIBase: "http://one.test/api/v1"},
			{Rig: "two", Owner: deployTestOwner, Name: deployTestName, APIBase: "http://two.test/api/v1"},
		}
	}
	var logged []string
	w.Logf = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }

	w.poll(context.Background())

	if len(logged) != 2 {
		t.Fatalf("log = %v, want one line per failing rig", logged)
	}
	joined := strings.Join(logged, "\n")
	for _, rig := range []string{"one", "two"} {
		if !strings.Contains(joined, rig+": "+deployTestRepo) {
			t.Errorf("log = %v, want a line about %s", logged, rig)
		}
	}
	w.poll(context.Background())
	if len(logged) != 2 {
		t.Errorf("log = %v, want each rig's line said once, not one per poll", logged)
	}
}

// TestDeployWatch_OneFailedWorkflowListLeavesTheRigUnread: one page failing
// ends that rig's read with ok false, so runs already read are not judged:
// nothing is raised or cleared, and the blind count moves.
func TestDeployWatch_OneFailedWorkflowListLeavesTheRigUnread(t *testing.T) {
	t.Parallel()
	failedDeploy := deployTestRun(80, deployWorkflowDeploy, "v0.1.3", deployRunFailed, deployTestNow.Add(-time.Hour), "release")
	greenDeploy := deployTestRun(81, deployWorkflowDeploy, "v0.1.3", deployRunSucceeded, deployTestNow.Add(-time.Minute), "release fix")
	failedStaging := deployTestRun(82, deployWorkflowStaging, "main", deployRunFailed, deployTestNow.Add(-time.Minute), "staging")
	api := &fakeDeployForgejo{runs: []forgejo.ActionRun{failedDeploy}}
	w, rec := newTestDeployWatch(t, api)

	w.poll(context.Background())
	if raised := rec.raisedAlerts(); len(raised) != 1 {
		t.Fatalf("raised = %+v, want the deploy failure first", raised)
	}

	api.runs = []forgejo.ActionRun{greenDeploy, failedStaging, failedDeploy}
	api.listErrFor = map[string]error{deployWorkflowHealth: fmt.Errorf("forgejo returned 500")}
	w.poll(context.Background())

	if raised, cleared := rec.raisedAlerts(), rec.clearedAlerts(); len(raised) != 1 || len(cleared) != 0 {
		t.Errorf("raised = %+v, cleared = %+v; want nothing new from an unread rig", raised, cleared)
	}
	if got := w.blind["fractals"].polls; got != 1 {
		t.Errorf("blind polls = %d, want 1: the failed read moved the blind count", got)
	}
}

// TestDeployWatch_AReadFailureKeepsTheOpenAlert is the other half: a Forgejo
// that is down answers nothing, which is not a green deploy.
func TestDeployWatch_AReadFailureKeepsTheOpenAlert(t *testing.T) {
	t.Parallel()
	run := deployTestRun(1153, deployWorkflowStaging, "main", deployRunFailed, deployTestNow.Add(-time.Hour), "fix: guard the retry")
	api := &fakeDeployForgejo{runs: []forgejo.ActionRun{run}}
	w, rec := newTestDeployWatch(t, api)

	w.poll(context.Background())

	api.listErr = fmt.Errorf("dial tcp: connection refused")
	w.poll(context.Background())

	if cleared := rec.clearedAlerts(); len(cleared) != 0 {
		t.Errorf("cleared = %+v, want no clear from a repository that answered nothing", cleared)
	}
	if failures := w.failures(); len(failures) != 1 {
		t.Errorf("failures = %+v, want the last picture kept", failures)
	}
}

// TestDeployWatch_ARigThatLeavesTheWatchLosesItsItem: a rig the town no longer
// lists is polled by nobody, so its item would sit in the dashboard forever.
// The escalation stays open — a repository that vanished is not a green deploy
// — but the picture is this poll's.
func TestDeployWatch_ARigThatLeavesTheWatchLosesItsItem(t *testing.T) {
	t.Parallel()
	run := deployTestRun(1153, deployWorkflowStaging, "main", deployRunFailed, deployTestNow.Add(-time.Hour), "fix: guard the retry")
	api := &fakeDeployForgejo{runs: []forgejo.ActionRun{run}}
	w, rec := newTestDeployWatch(t, api)

	w.poll(context.Background())
	if failures := w.failures(); len(failures) != 1 {
		t.Fatalf("failures = %+v, want the failure that was just raised", failures)
	}

	w.Repos = func() []deployRepo { return nil }
	w.poll(context.Background())

	if failures := w.failures(); len(failures) != 0 {
		t.Errorf("failures = %+v, want none for a rig the watch no longer polls", failures)
	}
	if cleared := rec.clearedAlerts(); len(cleared) != 0 {
		t.Errorf("cleared = %+v, want nothing: leaving the watch is not a green run", cleared)
	}
}

// TestDeployWatch_AFailureBeyondTheFirstRunPageIsStillSeen: the run list is
// paged, and more than a page of newer green health.yml runs on main must not
// hide a failed health.yml run on a tag behind them: the tag class has no run
// yet, so the next page is read.
func TestDeployWatch_AFailureBeyondTheFirstRunPageIsStillSeen(t *testing.T) {
	t.Parallel()
	var runs []forgejo.ActionRun
	for i := range deployWatchRunLimit + 1 {
		runs = append(runs, deployTestRun(int64(2000+i), deployWorkflowHealth, "main",
			deployRunSucceeded, deployTestNow.Add(-time.Duration(i)*time.Minute), "staging check"))
	}
	runs = append(runs, deployTestRun(1153, deployWorkflowHealth, "v0.1.3", deployRunFailed, deployTestNow.Add(-time.Hour), "release smoke"))
	api := &fakeDeployForgejo{runs: runs}
	w, rec := newTestDeployWatch(t, api)

	w.poll(context.Background())

	raised := rec.raisedAlerts()
	if len(raised) != 1 {
		t.Fatalf("raised = %+v, want the failure the second page holds", raised)
	}
	if want := deployFailedKeyPrefix + deployTestRepo + ":" + deployWorkflowHealth + ":" + deployRefTag; raised[0].Key != want {
		t.Errorf("key = %q, want %q", raised[0].Key, want)
	}
	if got := api.pagesFor(deployWorkflowHealth); !slices.Equal(got, []int{1, 2}) {
		t.Errorf("%s pages = %v, want the second page read for the unseen tag class", deployWorkflowHealth, got)
	}
}

// TestDeployWatch_AWindowWiderThanThePageBudgetIsSaid: paging stops at a
// budget per workflow, and a workflow that fills it with runs inside the
// window while a class is still unanswered is one the watch cannot see all of.
// It says so, naming the workflow, rather than passing for a quiet one.
func TestDeployWatch_AWindowWiderThanThePageBudgetIsSaid(t *testing.T) {
	t.Parallel()
	var runs []forgejo.ActionRun
	for i := range deployWatchRunLimit * deployWatchRunPages {
		runs = append(runs, deployTestRun(int64(3000+i), deployWorkflowHealth, "main",
			deployRunSucceeded, deployTestNow.Add(-time.Duration(i)*time.Minute), "staging check"))
	}
	api := &fakeDeployForgejo{runs: runs}
	w, _ := newTestDeployWatch(t, api)
	seedDeployState(t, w)
	var logged []string
	w.Logf = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }

	w.poll(context.Background())

	if got := api.pagesFor(deployWorkflowHealth); !slices.Equal(got, []int{1, 2, 3, 4, 5}) {
		t.Errorf("%s pages = %v, want the page budget spent once", deployWorkflowHealth, got)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "24h0m0s") || !strings.Contains(logged[0], deployWorkflowHealth) {
		t.Errorf("log = %v, want one line naming the workflow and the window the pages reach back", logged)
	}
}

// TestDeployWatch_AFailureBehindThePageBudgetGoesUnalarmed pins the cost of
// that budget: the read stops after deployWatchRunPages pages for a workflow,
// so a deploy that failed behind them is one no verdict covers. The watch says
// the reads stop short instead, and raises nothing rather than a failure it
// guessed at.
func TestDeployWatch_AFailureBehindThePageBudgetGoesUnalarmed(t *testing.T) {
	t.Parallel()
	pages := deployWatchRunLimit * deployWatchRunPages
	var runs []forgejo.ActionRun
	for i := range pages {
		runs = append(runs, deployTestRun(int64(3000+i), deployWorkflowHealth, "main",
			deployRunSucceeded, deployTestNow.Add(-time.Duration(i)*time.Minute), "staging check"))
	}
	runs = append(runs, deployTestRun(1153, deployWorkflowHealth, "v0.1.3", deployRunFailed,
		deployTestNow.Add(-time.Duration(pages)*time.Minute), "release smoke"))
	api := &fakeDeployForgejo{runs: runs}
	w, rec := newTestDeployWatch(t, api)
	seedDeployState(t, w)
	var logged []string
	w.Logf = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }

	w.poll(context.Background())

	if raised := rec.raisedAlerts(); len(raised) != 0 {
		t.Errorf("raised = %+v, want nothing: the failed run sits past the pages a poll reads", raised)
	}
	if cleared := rec.clearedAlerts(); len(cleared) != 0 {
		t.Errorf("cleared = %+v, want nothing: main is green and the failure behind the pages says nothing about it", cleared)
	}
	if failures := w.failures(); len(failures) != 0 {
		t.Errorf("failures = %+v, want an empty picture", failures)
	}
	if got := api.pagesFor(deployWorkflowHealth); !slices.Equal(got, []int{1, 2, 3, 4, 5}) {
		t.Errorf("%s pages = %v, want the budget spent and no more", deployWorkflowHealth, got)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "full pages") || !strings.Contains(logged[0], deployWorkflowHealth) {
		t.Errorf("log = %v, want one line saying the reads stop short of the window, naming the workflow", logged)
	}
}

// TestDeployWatch_TwoWorkflowsThatStopShortAreTwoLogLines: the spent-cap line
// is remembered per workflow, so two workflows of one rig that both stop short
// each say so once, rather than overwrite each other and repeat every poll.
func TestDeployWatch_TwoWorkflowsThatStopShortAreTwoLogLines(t *testing.T) {
	t.Parallel()
	var runs []forgejo.ActionRun
	for i := range deployWatchRunLimit * deployWatchRunPages {
		runs = append(runs,
			deployTestRun(int64(5000+i), deployWorkflowStaging, "feature/overtime",
				deployRunSucceeded, deployTestNow.Add(-time.Duration(i)*time.Minute), "branch build"),
			deployTestRun(int64(6000+i), deployWorkflowHealth, deployRefMain,
				deployRunSucceeded, deployTestNow.Add(-time.Duration(i)*time.Minute), "staging check"))
	}
	api := &fakeDeployForgejo{runs: runs}
	w, _ := newTestDeployWatch(t, api)
	seedDeployState(t, w)
	var logged []string
	w.Logf = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }

	w.poll(context.Background())
	w.poll(context.Background())

	if len(logged) != 2 {
		t.Fatalf("log = %v, want two lines over two polls, one per workflow", logged)
	}
	for _, wf := range []string{deployWorkflowStaging, deployWorkflowHealth} {
		if !slices.ContainsFunc(logged, func(line string) bool { return strings.Contains(line, wf) }) {
			t.Errorf("log = %v, want a line naming %s", logged, wf)
		}
	}
}

// TestDeployWatch_AFullPageThatAnswersEveryClassStopsPaging: a full page that
// answers every class of the workflow is not followed by a second page.
func TestDeployWatch_AFullPageThatAnswersEveryClassStopsPaging(t *testing.T) {
	t.Parallel()
	var runs []forgejo.ActionRun
	for i := range deployWatchRunLimit {
		ref := "main"
		if i%2 == 1 {
			ref = "v0.1.3"
		}
		runs = append(runs, deployTestRun(int64(4000+i), deployWorkflowHealth, ref, deployRunSucceeded,
			deployTestNow.Add(-time.Duration(i)*time.Minute), "health check"))
	}
	runs = append(runs, deployTestRun(4200, deployWorkflowHealth, "v0.1.2", deployRunFailed,
		deployTestNow.Add(-2*time.Hour), "old release"))
	api := &fakeDeployForgejo{runs: runs}
	w, rec := newTestDeployWatch(t, api)
	seedDeployState(t, w)

	w.poll(context.Background())

	if got := api.pagesFor(deployWorkflowHealth); !slices.Equal(got, []int{1}) {
		t.Errorf("%s pages = %v, want only page 1: the full page already answered both classes", deployWorkflowHealth, got)
	}
	if raised := rec.raisedAlerts(); len(raised) != 0 {
		t.Errorf("raised = %+v, want nothing: both classes were green on the page read", raised)
	}
}

// TestDeployWatch_ARunWithoutAStampIsNotJudged: a run the API sent no creation
// time for is one the watch cannot place in the window, so it decides nothing
// — not a failure to escalate, and not a green run to clear an alert with. The
// run behind it is read on its own stamp.
func TestDeployWatch_ARunWithoutAStampIsNotJudged(t *testing.T) {
	t.Parallel()
	unstamped := deployTestRun(1153, deployWorkflowStaging, "main", deployRunFailed, deployTestNow.Add(-time.Hour), "no stamp")
	unstamped.Created = ""
	green := deployTestRun(1154, deployWorkflowStaging, "main", deployRunSucceeded, deployTestNow.Add(-2*time.Hour), "with a stamp")
	api := &fakeDeployForgejo{runs: []forgejo.ActionRun{unstamped, green}}
	w, rec := newTestDeployWatch(t, api)
	seedDeployState(t, w)

	w.poll(context.Background())

	if raised := rec.raisedAlerts(); len(raised) != 0 {
		t.Errorf("raised = %+v, want nothing: a run with no stamp is not inside the window", raised)
	}
	if cleared := rec.clearedAlerts(); len(cleared) != 0 {
		t.Errorf("cleared = %+v, want nothing: no alert is open for this workflow", cleared)
	}
	if failures := w.failures(); len(failures) != 0 {
		t.Errorf("failures = %+v, want an empty picture", failures)
	}
}

// TestDeployWatch_APageWhoseStampsNoneParseIsNotFollowed: paging asks the
// oldest stamp on a page whether the window runs on behind it, and a page that
// carries no stamp at all cannot answer. The read stops there rather than
// spending the rest of the budget on pages it could not judge either.
func TestDeployWatch_APageWhoseStampsNoneParseIsNotFollowed(t *testing.T) {
	t.Parallel()
	var runs []forgejo.ActionRun
	for i := range deployWatchRunLimit {
		run := deployTestRun(int64(3000+i), deployWorkflowHealth, "main",
			deployRunSucceeded, deployTestNow.Add(-time.Duration(i)*time.Minute), "staging check")
		run.Created = ""
		runs = append(runs, run)
	}
	runs = append(runs, deployTestRun(1153, deployWorkflowHealth, "v0.1.3", deployRunFailed,
		deployTestNow.Add(-time.Hour), "release smoke"))
	api := &fakeDeployForgejo{runs: runs}
	w, rec := newTestDeployWatch(t, api)

	w.poll(context.Background())

	if got := api.pagesFor(deployWorkflowHealth); !slices.Equal(got, []int{1}) {
		t.Errorf("%s pages = %v, want only page 1: no stamp on it places the window", deployWorkflowHealth, got)
	}
	if raised := rec.raisedAlerts(); len(raised) != 0 {
		t.Errorf("raised = %+v, want nothing: the read stopped at a page it cannot judge", raised)
	}
}

// TestDeployWatch_StateSurvivesARestart pins what the state file is for: a
// daemon that restarts while a deploy is red does not re-raise the alert.
func TestDeployWatch_StateSurvivesARestart(t *testing.T) {
	t.Parallel()
	run := deployTestRun(77, deployWorkflowDeploy, "v0.1.3", deployRunFailed, deployTestNow.Add(-time.Minute), "chore: release v0.1.3")
	api := &fakeDeployForgejo{runs: []forgejo.ActionRun{run}}
	w, _ := newTestDeployWatch(t, api)
	w.poll(context.Background())

	// The next daemon reads the same state file.
	next, nextRec := newTestDeployWatch(t, api)
	next.State = w.State
	next.poll(context.Background())

	if raised := nextRec.raisedAlerts(); len(raised) != 0 {
		t.Errorf("raised = %+v, want nothing: the alert state file says this run is already escalated", raised)
	}
	// And a green run still clears what the earlier daemon raised.
	api.runs = append(api.runs, deployTestRun(78, deployWorkflowDeploy, "v0.1.3", deployRunSucceeded, deployTestNow.Add(-time.Second), "release"))
	next.poll(context.Background())
	if cleared := nextRec.clearedAlerts(); len(cleared) != 1 {
		t.Errorf("cleared = %+v, want the alert a previous daemon raised", cleared)
	}
}

// TestDeployWatch_AStateFileThatRecordedAPushLoads: a state file a daemon wrote
// while it still pushed loads, and the run it names is not raised again.
func TestDeployWatch_AStateFileThatRecordedAPushLoads(t *testing.T) {
	t.Parallel()
	run := deployTestRun(77, deployWorkflowDeploy, "v0.1.3", deployRunFailed, deployTestNow.Add(-time.Minute), "chore: release v0.1.3")
	api := &fakeDeployForgejo{runs: []forgejo.ActionRun{run}}
	w, rec := newTestDeployWatch(t, api)
	key := "deploy-failed:" + deployTestRepo + ":" + deployWorkflowDeploy
	writeJSONFile(t, w.State, map[string]any{
		"open": map[string]any{key: map[string]any{"run": 77, "severity": config.SeverityHigh, "pushed": true}},
	})

	w.poll(context.Background())

	if raised := rec.raisedAlerts(); len(raised) != 0 {
		t.Errorf("raised = %+v, want nothing: the state file names run 77 as already escalated at high", raised)
	}
}

// TestDeployWatch_RestartWithFailedJobsReadKeepsHighSeverity: the state file
// says health.yml on main is high because its prod smoke failed, and the
// daemon that restarts into that state cannot read the jobs. The read is
// best-effort, so it may not talk the standing alert down: an unread list is
// not an answer that the prod job was fine.
func TestDeployWatch_RestartWithFailedJobsReadKeepsHighSeverity(t *testing.T) {
	t.Parallel()
	run := deployTestRun(9, deployWorkflowHealth, deployRefMain, deployRunFailed, deployTestNow.Add(-time.Minute), "release smoke")
	api := &fakeDeployForgejo{
		runs: []forgejo.ActionRun{run},
		jobs: map[int64][]forgejo.ActionRunJob{9: {deployTestJob(9, deployHealthProdJob, deployRunFailed)}},
	}
	w, rec := newTestDeployWatch(t, api)

	w.poll(context.Background())

	raised := rec.raisedAlerts()
	if len(raised) != 1 || raised[0].Severity != config.SeverityHigh {
		t.Fatalf("raised = %+v, want the prod smoke's one high escalation", raised)
	}

	// The next daemon reads the same state file with the jobs call failing.
	api.jobErr = fmt.Errorf("dial tcp: connection refused")
	next, nextRec := newTestDeployWatch(t, api)
	next.State = w.State
	next.poll(context.Background())

	if raised := nextRec.raisedAlerts(); len(raised) != 0 {
		t.Errorf("raised = %+v, want nothing: an unread jobs list is no answer about the prod smoke, and must not re-raise the standing high alert at medium", raised)
	}
}

// TestDeployWatch_UnreadJobsOfANewRunDoNotCarryAnotherRunsHigh: the open
// alert is high because run 9's prod smoke failed. Run 10 then fails under the
// same key and its jobs cannot be read. The standing high was earned by run 9,
// so run 10 alerts at the level the workflow alone implies, not high.
func TestDeployWatch_UnreadJobsOfANewRunDoNotCarryAnotherRunsHigh(t *testing.T) {
	t.Parallel()
	first := deployTestRun(9, deployWorkflowHealth, deployRefMain, deployRunFailed, deployTestNow.Add(-time.Hour), "release smoke")
	api := &fakeDeployForgejo{
		runs: []forgejo.ActionRun{first},
		jobs: map[int64][]forgejo.ActionRunJob{9: {deployTestJob(9, deployHealthProdJob, deployRunFailed)}},
	}
	w, rec := newTestDeployWatch(t, api)
	w.poll(context.Background())
	if raised := rec.raisedAlerts(); len(raised) != 1 || raised[0].Severity != config.SeverityHigh {
		t.Fatalf("raised = %+v, want the prod smoke's one high escalation", raised)
	}

	second := deployTestRun(10, deployWorkflowHealth, deployRefMain, deployRunFailed, deployTestNow.Add(-time.Minute), "release smoke")
	api.runs = []forgejo.ActionRun{first, second}
	api.jobErr = fmt.Errorf("dial tcp: connection refused")
	w.poll(context.Background())

	raised := rec.raisedAlerts()
	if len(raised) != 2 || raised[1].Severity == config.SeverityHigh {
		t.Errorf("raised = %+v, want run 10 raised below high: its jobs were never read", raised)
	}
}

// TestDeployWatch_ARaiseThatDidNotLandIsRetried: the state records a
// delivery, so a dropped escalation is raised again by the next poll instead
// of being remembered as sent.
func TestDeployWatch_ARaiseThatDidNotLandIsRetried(t *testing.T) {
	t.Parallel()
	run := deployTestRun(1153, deployWorkflowStaging, "main", deployRunFailed, deployTestNow.Add(-time.Hour), "fix: guard the retry")
	api := &fakeDeployForgejo{runs: []forgejo.ActionRun{run}}
	w, rec := newTestDeployWatch(t, api)
	rec.raiseErr = fmt.Errorf("gt escalate: exit 1")

	w.poll(context.Background())

	rec.mu.Lock()
	rec.raiseErr = nil
	rec.mu.Unlock()
	w.poll(context.Background())

	if raised := rec.raisedAlerts(); len(raised) != 1 {
		t.Errorf("raised = %+v, want the retry that landed", raised)
	}
}

// TestDeployWatch_AClearThatDidNotLandIsRetried: the clear is the alert's
// whole purpose, so one that did not land leaves the alert open and the next
// poll tries again.
func TestDeployWatch_AClearThatDidNotLandIsRetried(t *testing.T) {
	t.Parallel()
	failed := deployTestRun(1153, deployWorkflowStaging, "main", deployRunFailed, deployTestNow.Add(-time.Hour), "fix: guard the retry")
	green := deployTestRun(1154, deployWorkflowStaging, "main", deployRunSucceeded, deployTestNow.Add(-time.Minute), "fix: guard the retry")
	api := &fakeDeployForgejo{runs: []forgejo.ActionRun{failed}}
	w, rec := newTestDeployWatch(t, api)
	w.poll(context.Background())

	rec.mu.Lock()
	rec.clearErr = fmt.Errorf("gt escalate clear: exit 1")
	rec.mu.Unlock()
	api.runs = []forgejo.ActionRun{failed, green}
	w.poll(context.Background())

	if cleared := rec.clearedAlerts(); len(cleared) != 0 {
		t.Fatalf("cleared = %+v, want the dropped clear recorded nowhere", cleared)
	}
	if failures := w.failures(); len(failures) != 1 {
		t.Errorf("failures = %+v, want the item kept while the alert it belongs to is still open", failures)
	}

	rec.mu.Lock()
	rec.clearErr = nil
	rec.mu.Unlock()
	w.poll(context.Background())

	if cleared := rec.clearedAlerts(); len(cleared) != 1 {
		t.Errorf("cleared = %+v, want the retry that landed", cleared)
	}
	if failures := w.failures(); len(failures) != 0 {
		t.Errorf("failures = %+v, want the picture green once the clear landed", failures)
	}
}

// TestDeployWatch_AnUnreadableStateFileStillWatches: a state file the watch
// cannot parse is logged and treated as empty, so the deploy that fails while
// it is corrupt is still raised.
func TestDeployWatch_AnUnreadableStateFileStillWatches(t *testing.T) {
	t.Parallel()
	run := deployTestRun(1153, deployWorkflowStaging, "main", deployRunFailed, deployTestNow.Add(-time.Hour), "fix: guard the retry")
	api := &fakeDeployForgejo{runs: []forgejo.ActionRun{run}}
	w, rec := newTestDeployWatch(t, api)
	w.State = filepath.Join(t.TempDir(), deployWatchStateFile)
	if err := os.WriteFile(w.State, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("writing the state file: %v", err)
	}
	var logged []string
	w.Logf = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }

	w.poll(context.Background())

	if raised := rec.raisedAlerts(); len(raised) != 1 {
		t.Errorf("raised = %+v, want the failure raised over the unreadable state", raised)
	}
	if len(logged) == 0 || !strings.Contains(strings.Join(logged, "\n"), "reading") {
		t.Errorf("log = %v, want the unreadable state file said once", logged)
	}
}

// TestDeployWatch_ATitleWithControlCharactersIsSanitised: a commit title is
// whatever its author wrote, and it becomes a bead title.
func TestDeployWatch_ATitleWithControlCharactersIsSanitised(t *testing.T) {
	t.Parallel()
	run := deployTestRun(1153, deployWorkflowStaging, "main", deployRunFailed, deployTestNow.Add(-time.Hour), "fix:\x00 the \x1b[31mred\x1b[0m retry\n(gt-abc)")
	api := &fakeDeployForgejo{runs: []forgejo.ActionRun{run}}
	w, rec := newTestDeployWatch(t, api)

	w.poll(context.Background())

	raised := rec.raisedAlerts()
	if len(raised) != 1 {
		t.Fatalf("raised = %+v, want one escalation", raised)
	}
	if strings.ContainsAny(raised[0].Message, "\x00\x1b") || strings.Contains(raised[0].Message, "\n(gt-abc)") {
		t.Errorf("message = %q, want the control characters gone and the newline folded into the line", raised[0].Message)
	}
	if !strings.Contains(raised[0].Message, "retry (gt-abc)") {
		t.Errorf("message = %q, want the title's text kept", raised[0].Message)
	}
}

// TestDeployWatch_NoClientIsLoggedOnceAndRaisesNothing: a Forgejo instance the
// watch has no client for is a read it cannot make, which is not a green
// deploy and not a failure either.
func TestDeployWatch_NoClientIsLoggedOnceAndRaisesNothing(t *testing.T) {
	t.Parallel()
	w, rec := newTestDeployWatch(t, &fakeDeployForgejo{})
	w.API = func(string) (deployRunAPI, error) { return nil, fmt.Errorf("no token") }
	var logged []string
	w.Logf = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }

	w.poll(context.Background())
	w.poll(context.Background())

	if raised := rec.raisedAlerts(); len(raised) != 0 {
		t.Errorf("raised = %+v, want nothing from a repository no client can read", raised)
	}
	if len(logged) != 1 {
		t.Errorf("log = %v, want the one reason, not one per poll", logged)
	}
}

// TestDeployWatch_StartsOnALaterPassWhenItCouldNotBuildOne: the landing worker
// manager calls the starter on every pass, and the first passes are exactly
// when a town's rigs or viewer token may not be there yet. A watch that gave
// up there would be an alarm that is off, so the next pass tries again.
func TestDeployWatch_StartsOnALaterPassWhenItCouldNotBuildOne(t *testing.T) {
	t.Parallel()
	d, _ := daemonWithRecorder(t)
	d.ctx = t.Context()
	var attempts int
	built := make(chan struct{}, 1)
	d.deployWatchBuild = func() (*deployWatch, string) {
		attempts++
		if attempts < 3 {
			return nil, "no rig names a Forgejo repository"
		}
		w := newDeployWatch()
		w.Repos = func() []deployRepo { return nil }
		w.State = filepath.Join(t.TempDir(), deployWatchStateFile)
		w.Logf = func(string, ...any) {}
		built <- struct{}{}
		return w, ""
	}

	d.startDeployWatch()
	d.startDeployWatch()
	if d.watchDeploy() != nil {
		t.Fatal("the watch started from a pass that could not build one")
	}
	d.startDeployWatch()
	waitForSignal(t, built, "the third pass never built the watch")

	if attempts != 3 {
		t.Errorf("build attempts = %d, want one per pass until one succeeds", attempts)
	}
	if d.watchDeploy() == nil {
		t.Error("watchDeploy = nil, want the watch the third pass built")
	}
	// A later pass starts nothing further.
	d.startDeployWatch()
	if attempts != 3 {
		t.Errorf("build attempts = %d, want no fourth attempt once a watch runs", attempts)
	}
}

// TestProductionDeployWatch_WiresTheTown pins the builder the daemon runs: the
// repositories are the landing worker's rigs read from their own Forgejo
// blocks, the state file lives under <town>/.runtime, and the viewer client
// comes from the configured token dir. A town it cannot build one for comes
// back with the reason the starter logs and retries on.
func TestProductionDeployWatch_WiresTheTown(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	const rigName = "fractals"
	writeKnownRigs(t, townRoot, rigName)
	forgejoRigConfig(t, townRoot, rigName)
	tokenDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tokenDir, "forgejo-viewer.env"), []byte("FORGEJO_TOKEN=secret\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	newDaemon := func(root, dir string) *Daemon {
		d := &Daemon{logger: discardLogger, config: &Config{TownRoot: root},
			patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{LandingWorker: &LandingWorkerConfig{
				Forgejo: &config.ForgejoWorkerConfig{TokenDir: dir}}}}}
		// The watch's rig list resolves each rig's repo-committed settings
		// through the daemon's git seam, so the unit tier reads a fake world
		// rather than starting git.
		useGitfake(t, d)
		return d
	}

	d := newDaemon(townRoot, tokenDir)
	w, hold := d.productionDeployWatch()
	if w == nil {
		t.Fatalf("productionDeployWatch = nil, %q; want the watch for a rig with a Forgejo repository", hold)
	}
	if hold != "" {
		t.Errorf("hold = %q, want none beside a watch", hold)
	}
	if want := filepath.Join(townRoot, ".runtime", deployWatchStateFile); w.State != want {
		t.Errorf("state = %q, want %q", w.State, want)
	}
	repos := w.Repos()
	want := deployRepo{Rig: rigName, Owner: "gastown", Name: "gastown", APIBase: "https://forgejo.example/api/v1"}
	if len(repos) != 1 || repos[0] != want {
		t.Fatalf("repos = %+v, want %+v", repos, want)
	}
	if _, err := w.API(repos[0].APIBase); err != nil {
		t.Errorf("client = %v, want the viewer client the token dir builds", err)
	}

	// The two holds the starter retries on: a town with no rig to poll, and
	// one whose viewer token is not there yet.
	if w, hold := newDaemon(t.TempDir(), tokenDir).productionDeployWatch(); w != nil || !strings.Contains(hold, "no rig names a Forgejo repository") {
		t.Errorf("productionDeployWatch = %v, %q; want no watch and the rig reason", w, hold)
	}
	if w, hold := newDaemon(townRoot, t.TempDir()).productionDeployWatch(); w != nil || !strings.Contains(hold, "token") {
		t.Errorf("productionDeployWatch = %v, %q; want no watch and the token reason", w, hold)
	}
}

// endpointTransport answers each request in process, so the test exercises the
// real client's request building without a socket.
type endpointTransport struct{ h http.Handler }

func (tr endpointTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	tr.h.ServeHTTP(rec, r)
	resp := rec.Result()
	resp.Request = r
	return resp, nil
}

// TestDeployWatch_TokenNeverReachesTheAlert drives the watch through the real
// viewer client: the token authenticates the read and appears nowhere else —
// not in a run's text, and so not in an escalation.
func TestDeployWatch_TokenNeverReachesTheAlert(t *testing.T) {
	t.Parallel()
	const secret = "viewer-token-that-must-not-be-printed"
	var auth string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			// A release run, so an escalation is written and checked for the token.
			_, _ = io.WriteString(w, `{"total_count":1,"workflow_runs":[{"id":77,"status":"failure","title":"chore: release v0.1.3","prettyref":"v0.1.3","workflow_id":".forgejo/workflows/deploy.yml","created":"2026-10-15T17:00:00Z","html_url":"http://forgejo.test/acme/fractals-nextjs/actions/runs/77"}]}`)
		case strings.HasSuffix(r.URL.Path, "/jobs"):
			_, _ = io.WriteString(w, `[{"id":1,"run_id":77,"name":"deploy-production","status":"failure"}]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	client, err := forgejo.NewClient(config.ForgejoRoleViewer,
		forgejo.WithToken(secret),
		forgejo.WithBaseURL("http://forgejo.test/api/v1"),
		forgejo.WithHTTPClient(&http.Client{Transport: endpointTransport{h: handler}}))
	if err != nil {
		t.Fatalf("forgejo client: %v", err)
	}
	w, rec := newTestDeployWatch(t, client)

	w.poll(context.Background())

	if auth != "token "+secret {
		t.Errorf("Authorization = %q, want the viewer token", auth)
	}
	raised := rec.raisedAlerts()
	if len(raised) != 1 {
		t.Fatalf("raised = %+v, want one escalation", raised)
	}
	if strings.Contains(raised[0].Message, secret) {
		t.Errorf("the escalation carries the token: %q", raised[0].Message)
	}
}

// TestDeployWatch_StateFileIsReadable pins the state file's shape, the one
// thing that outlives the process.
func TestDeployWatch_StateFileIsReadable(t *testing.T) {
	t.Parallel()
	run := deployTestRun(1153, deployWorkflowStaging, "main", deployRunFailed, deployTestNow.Add(-time.Hour), "fix: guard the retry")
	api := &fakeDeployForgejo{runs: []forgejo.ActionRun{run}}
	w, _ := newTestDeployWatch(t, api)
	w.State = filepath.Join(t.TempDir(), "deploy-watch.json")

	w.poll(context.Background())

	data, err := os.ReadFile(w.State)
	if err != nil {
		t.Fatalf("state file: %v", err)
	}
	var st deployWatchState
	if err := json.Unmarshal([]byte(data), &st); err != nil {
		t.Fatalf("state file %s: %v", data, err)
	}
	key := "deploy-failed:" + deployTestRepo + ":" + deployWorkflowStaging
	if open, ok := st.Open[key]; !ok || open.Run != 1153 {
		t.Errorf("state = %+v, want %s open on run 1153", st.Open, key)
	}
}

// TestDeployWatch_AStateFileWithoutASummaryGainsOne: the item the attention
// queue shows is part of the record, so a poll that fills one in writes it.
// A daemon that restarted onto a state file with no summary would otherwise
// lose the item of an alert it raised and never re-raise it.
func TestDeployWatch_AStateFileWithoutASummaryGainsOne(t *testing.T) {
	t.Parallel()
	run := deployTestRun(1153, deployWorkflowStaging, "main", deployRunFailed, deployTestNow.Add(-time.Hour), "fix: guard the retry")
	api := &fakeDeployForgejo{runs: []forgejo.ActionRun{run}}
	w, rec := newTestDeployWatch(t, api)
	key := deployFailedKeyPrefix + deployTestRepo + ":" + deployWorkflowStaging
	// What a state file written by an older daemon holds: the run and the
	// severity, and nothing the item shows.
	data, err := json.Marshal(deployWatchState{Open: map[string]deployOpenRun{
		key: {Run: 1153, Severity: config.SeverityMedium},
	}})
	if err != nil {
		t.Fatalf("state: %v", err)
	}
	if err := os.WriteFile(w.State, data, 0o600); err != nil {
		t.Fatalf("writing the state file: %v", err)
	}

	w.poll(context.Background())

	if raised := rec.raisedAlerts(); len(raised) != 0 {
		t.Errorf("raised = %+v, want nothing: the state file names this run already", raised)
	}
	stored, err := os.ReadFile(w.State)
	if err != nil {
		t.Fatalf("state file: %v", err)
	}
	var st deployWatchState
	if err := json.Unmarshal(stored, &st); err != nil {
		t.Fatalf("state file %s: %v", stored, err)
	}
	if open := st.Open[key]; open.Summary == "" || open.Rig != "fractals" {
		t.Errorf("state = %+v, want the item the alert was raised with written alongside it", st.Open[key])
	}
}

// deployTestWorkflow is the watch's own table entry for a workflow file, so
// a test asserts against the ref classes the poll filters on rather than a
// copy of them.
func deployTestWorkflow(t *testing.T, file string) deployWorkflow {
	t.Helper()
	for _, wf := range deployWorkflows {
		if wf.File == file {
			return wf
		}
	}
	t.Fatalf("deployWorkflows has no entry for %s", file)
	return deployWorkflow{}
}

// TestDeployWatch_ACancelledRunCountsAsAFailureAndAnInFlightOneDoesNot pins
// the two statuses a run may end or hold that are not a plain failure: the
// bead counts a cancelled run as failed, and a newer run still in flight
// says nothing either way, so it clears nothing.
func TestDeployWatch_ACancelledRunCountsAsAFailureAndAnInFlightOneDoesNot(t *testing.T) {
	t.Parallel()
	cancelled := deployTestRun(70, deployWorkflowTeardown, "v0.1.3", deployRunCancelled, deployTestNow.Add(-time.Hour), "teardown v0.1.3")
	api := &fakeDeployForgejo{runs: []forgejo.ActionRun{cancelled}}
	w, rec := newTestDeployWatch(t, api)

	w.poll(context.Background())

	raised := rec.raisedAlerts()
	if len(raised) != 1 || raised[0].Severity != config.SeverityHigh {
		t.Fatalf("raised = %+v, want one high escalation for a cancelled release run", raised)
	}

	running := deployTestRun(71, deployWorkflowTeardown, "v0.1.3", "running", deployTestNow.Add(-time.Minute), "teardown v0.1.3")
	api.runs = []forgejo.ActionRun{cancelled, running}
	w.poll(context.Background())

	if cleared := rec.clearedAlerts(); len(cleared) != 0 {
		t.Errorf("cleared = %+v, want nothing: a run still in flight is not a green one", cleared)
	}
	if raised := rec.raisedAlerts(); len(raised) != 1 {
		t.Errorf("raised = %+v, want no second escalation for the run in flight", raised)
	}
	// The alert the cancelled run raised is still open, so its item is still
	// in the picture: the run in flight supersedes nothing.
	if failures := w.failures(); len(failures) != 1 || failures[0].RunID != 70 {
		t.Errorf("failures = %+v, want the cancelled run's item kept", failures)
	}
}

// TestDeployWatch_WorkflowRefAndSeverity is the classification table: which
// workflows are deploys, on which refs, at which severity. A run that matches
// no row is not a deploy and raises nothing.
func TestDeployWatch_WorkflowRefAndSeverity(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		workflow string
		ref      string
		jobs     []string
		wantRef  string
		wantSev  string
	}{
		{"staging on main", deployWorkflowStaging, "main", nil, deployRefMain, config.SeverityMedium},
		{"staging on a tag", deployWorkflowStaging, "v0.1.3", nil, deployRefTag, ""},
		{"deploy on a tag", deployWorkflowDeploy, "v0.1.3", nil, deployRefTag, config.SeverityHigh},
		{"deploy on main", deployWorkflowDeploy, "main", nil, deployRefMain, ""},
		{"teardown on a tag", deployWorkflowTeardown, "v1.0.0", nil, deployRefTag, config.SeverityHigh},
		{"teardown on main", deployWorkflowTeardown, "main", nil, deployRefMain, ""},
		{"health prod smoke", deployWorkflowHealth, "v0.1.3", []string{deployHealthProdJob}, deployRefTag, config.SeverityHigh},
		{"health on a tag, jobs unread", deployWorkflowHealth, "v0.1.3", nil, deployRefTag, config.SeverityHigh},
		{"health staging check", deployWorkflowHealth, "main", []string{"staging-integration"}, deployRefMain, config.SeverityMedium},
		{"health on main, jobs unread", deployWorkflowHealth, "main", nil, deployRefMain, config.SeverityMedium},
		{"health on main naming a prod smoke", deployWorkflowHealth, "main", []string{deployHealthProdJob}, deployRefMain, config.SeverityHigh},
		{"flight check on main", deployWorkflowFlightCheck, "main", nil, deployRefMain, config.SeverityMedium},
		{"flight check on a tag", deployWorkflowFlightCheck, "v0.1.3", nil, deployRefTag, ""},
		{"a candidate branch", deployWorkflowStaging, "land/gt-abc", nil, "", ""},
		{"a branch named like a tag", deployWorkflowDeploy, "verify", nil, "", ""},
		{"a branch named v2-migration", deployWorkflowDeploy, "v2-migration", nil, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if class := deployRefClass(tc.ref); class != tc.wantRef {
				t.Errorf("deployRefClass(%q) = %q, want %q", tc.ref, class, tc.wantRef)
			}
			if got := deploySeverity(deployTestWorkflow(t, tc.workflow), deployRefClass(tc.ref), tc.jobs); got != tc.wantSev {
				t.Errorf("%s on %s = %q, want %q", tc.workflow, tc.ref, got, tc.wantSev)
			}
		})
	}
	for workflowID, want := range map[string]string{
		".forgejo/workflows/" + deployWorkflowStaging: deployWorkflowStaging,
		deployWorkflowDeploy:                          deployWorkflowDeploy,
		".forgejo/workflows/gate.yml":                 "",
		"":                                            "",
	} {
		if got := deployRunWorkflow(workflowID); got != want {
			t.Errorf("deployRunWorkflow(%q) = %q, want %q", workflowID, got, want)
		}
	}
}

// TestDeployWatch_EachRepositoryIsReadThroughItsOwnInstance pins the seam the
// API is: a rig is read through the host its own config names, so a
// same-named repository on another Forgejo instance is never read as this
// rig's.
func TestDeployWatch_EachRepositoryIsReadThroughItsOwnInstance(t *testing.T) {
	t.Parallel()
	one := &fakeDeployForgejo{runs: []forgejo.ActionRun{deployTestRun(1, deployWorkflowStaging, "main", deployRunFailed, deployTestNow.Add(-time.Minute), "one")}}
	two := &fakeDeployForgejo{runs: []forgejo.ActionRun{deployTestRun(2, deployWorkflowStaging, "main", deployRunFailed, deployTestNow.Add(-time.Minute), "two")}}
	byBase := map[string]deployRunAPI{
		"http://one.test/api/v1": one,
		"http://two.test/api/v1": two,
	}
	w, rec := newTestDeployWatch(t, one)
	var asked []string
	w.API = func(base string) (deployRunAPI, error) {
		asked = append(asked, base)
		api, ok := byBase[base]
		if !ok {
			return nil, fmt.Errorf("no client for %s", base)
		}
		return api, nil
	}
	w.Repos = func() []deployRepo {
		return []deployRepo{
			{Rig: "one", Owner: "acme", Name: deployTestName, APIBase: "http://one.test/api/v1"},
			{Rig: "two", Owner: "acme", Name: deployTestName, APIBase: "http://two.test/api/v1"},
		}
	}

	w.poll(context.Background())

	if one.lists != len(deployWorkflows) || two.lists != len(deployWorkflows) {
		t.Errorf("lists = %d and %d, want each repository read once per workflow through its own instance", one.lists, two.lists)
	}
	// Each repository asks its own instance for one list per workflow, then for the failed run's jobs.
	instances := map[string]bool{}
	for _, base := range asked {
		instances[base] = true
	}
	if len(instances) != 2 || !instances["http://one.test/api/v1"] || !instances["http://two.test/api/v1"] {
		t.Errorf("clients asked for = %v, want each repository's own API base and no other", asked)
	}
	if raised := rec.raisedAlerts(); len(raised) != 2 {
		t.Errorf("raised = %+v, want one per repository", raised)
	}
}

// TestDeployWatch_AGreenRunClearsAnAlertWhoseStateFileIsGone: the state file
// says which alerts this process raised, and a town whose file was deleted
// still has the escalation beads. A green run closes them once, then trusts
// the state it wrote.
func TestDeployWatch_AGreenRunClearsAnAlertWhoseStateFileIsGone(t *testing.T) {
	t.Parallel()
	green := deployTestRun(1154, deployWorkflowStaging, "main", deployRunSucceeded, deployTestNow.Add(-time.Minute), "fix: guard the retry")
	api := &fakeDeployForgejo{runs: []forgejo.ActionRun{green}}
	w, rec := newTestDeployWatch(t, api)

	w.poll(context.Background())

	cleared := rec.clearedAlerts()
	if len(cleared) != 1 {
		t.Fatalf("cleared = %+v, want one clear for a state file that was never written", cleared)
	}
	if !strings.Contains(cleared[0].Reason, "1154") {
		t.Errorf("clear reason = %q, want the run that cleared it", cleared[0].Reason)
	}
	w.poll(context.Background())
	if again := rec.clearedAlerts(); len(again) != 1 {
		t.Errorf("cleared = %+v, want the clear once, not one per poll", again)
	}

	// The next daemon reads the state this one wrote, so it clears nothing.
	next, nextRec := newTestDeployWatch(t, api)
	next.State = w.State
	next.poll(context.Background())
	if cleared := nextRec.clearedAlerts(); len(cleared) != 0 {
		t.Errorf("cleared = %+v, want nothing once the state file names the alerts", cleared)
	}
}

// TestCollectDeployFailures_ItemsCarryTheRuleAndOwner pins the queue's half:
// the failures the watch found appear as deploy.failed items the dashboard's
// Attention panel and the wake monitor read.
func TestCollectDeployFailures_ItemsCarryTheRuleAndOwner(t *testing.T) {
	t.Parallel()
	d, _ := daemonWithRecorder(t)
	w := newDeployWatch()
	w.failing = map[string][]deployFailure{
		"fractals": {{
			Rig: "fractals", Repo: deployTestRepo, Workflow: deployWorkflowStaging,
			Key:      "deploy-failed:" + deployTestRepo + ":" + deployWorkflowStaging,
			Severity: config.SeverityMedium, RunID: 1153,
			Summary: deployTestRepo + " " + deployWorkflowStaging + " run 1153 failed on main",
		}},
	}
	d.deployW.Store(w)

	s := &attentionSources{d: d, now: deployTestNow}
	items, err := s.collectDeployFailures(context.Background())
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("items = %+v, want one", items)
	}
	got := items[0]
	if got.Kind != attention.KindDeployFailed {
		t.Errorf("kind = %q, want %q", got.Kind, attention.KindDeployFailed)
	}
	if got.Rig != "fractals" || !strings.Contains(got.Summary, "run 1153") {
		t.Errorf("item = %+v, want the rig and the run", got)
	}
	rule := attention.RuleFor(got)
	if rule != attention.RuleDeployFailed {
		t.Errorf("rule = %q, want %q", rule, attention.RuleDeployFailed)
	}
	if flags, ok := attention.Flags(rule); !ok || !flags.Wake {
		t.Errorf("flags = %+v, want a rule that wakes", flags)
	}
}

// TestPatrolGuardDeployWatch: a panic in one poll ends that poll, not the watch.
func TestPatrolGuardDeployWatch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d, _ := daemonWithRecorder(t)
		clk := clockwork.NewFakeClockAt(deployTestNow)
		w := newDeployWatch()
		w.onPanic = func(r any) { d.noteHeartbeatStepPanic("patrol:deploy_watch", r) }
		w.clk = clk
		var polls atomic.Int32
		w.Repos = func() []deployRepo {
			if polls.Add(1) == 1 {
				panic("poll boom")
			}
			return nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go w.run(ctx)
		synctest.Wait()
		waited := polls.Load() == 1
		clk.Advance(deployWatchInterval)
		synctest.Wait()
		if recs := d.heartbeatPanics.since(time.Time{}); !waited || polls.Load() != 2 || len(recs) != 1 || recs[0].step != "patrol:deploy_watch" || recs[0].value != "poll boom" {
			t.Errorf("polls = %d, heartbeat panics = %+v, want one poll before the interval, two after, and one patrol:deploy_watch record", polls.Load(), recs)
		}
	})
}

// TestDeployWatchPanicHookRecords: the hook wireDeployWatchPanic sets records a poll panic as patrol:deploy_watch.
func TestDeployWatchPanicHookRecords(t *testing.T) {
	t.Parallel()
	d, _ := daemonWithRecorder(t)
	w := newDeployWatch()
	d.wireDeployWatchPanic(w)
	w.onPanic("wiring boom")
	if recs := d.heartbeatPanics.since(time.Time{}); len(recs) != 1 || recs[0].step != "patrol:deploy_watch" || recs[0].value != "wiring boom" {
		t.Errorf("heartbeat panics = %+v, want one patrol:deploy_watch record with the wiring boom value", recs)
	}
}

// TestDeployWatchPanicHookNilSafe: with no hook set, a poll panic is recovered and does not panic again.
func TestDeployWatchPanicHookNilSafe(t *testing.T) {
	t.Parallel()
	w := newDeployWatch()
	var polled bool
	w.Repos = func() []deployRepo {
		polled = true
		panic("poll boom")
	}
	w.guardPoll(t.Context())
	if !polled {
		t.Errorf("Repos was not called, so the poll never panicked")
	}
}
