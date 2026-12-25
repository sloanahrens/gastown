package forgejo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newProbeClient builds a client the way the town health probe does: no role
// token, an explicit instance.
func newProbeClient(t *testing.T, h http.Handler) *Client {
	t.Helper()
	c, err := NewClient("",
		WithoutToken(),
		WithBaseURL(testBase),
		WithHTTPClient(&http.Client{Transport: handlerTransport{h}}))
	require.NoError(t, err)
	return c
}

// TestVersionReadsTheUnauthenticatedEndpoint: the liveness probe asks
// /version and sends no Authorization header, so it works on an instance
// whose token file is missing — which is exactly when an operator needs to
// know whether the instance itself is up (gt-fn9e6.11).
func TestVersionReadsTheUnauthenticatedEndpoint(t *testing.T) {
	t.Parallel()
	rec := &recorder{body: []byte(`{"version":"16.0.5"}`)}
	v, err := newProbeClient(t, rec).Version(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "16.0.5", v.Version)
	assert.Equal(t, "/api/v1/version", rec.req.URL.Path)
	assert.Empty(t, rec.req.Header.Get("Authorization"), "the version probe must send no token")
}

// TestVersionNon2xxIsAnError: a non-2xx answer is a failure, not a version.
func TestVersionNon2xxIsAnError(t *testing.T) {
	t.Parallel()
	rec := &recorder{status: http.StatusServiceUnavailable, body: []byte(`{"message":"down"}`)}
	_, err := newProbeClient(t, rec).Version(context.Background())
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusServiceUnavailable, apiErr.StatusCode)
}

// TestWaitingRunReadsTheOldestQueuedRun: the run queue read asks for the runs
// a runner has not picked up, and answers with the oldest one — a run that
// started is not in the queue whatever its status (gt-fn9e6.56).
func TestWaitingRunReadsTheOldestQueuedRun(t *testing.T) {
	t.Parallel()
	rec := &recorder{body: []byte(`{"workflow_runs":[
		{"id":41,"status":"blocked","created":"2026-10-05T11:20:00Z","started":"0001-01-01T00:00:00Z"},
		{"id":42,"status":"waiting","created":"2026-10-05T11:40:00Z","started":"0001-01-01T00:00:00Z"},
		{"id":43,"status":"waiting","created":"2026-10-05T11:10:00Z","started":"2026-10-05T11:11:00Z"},
		{"id":44,"status":"success","created":"2026-10-05T11:00:00Z","started":"2026-10-05T11:00:00Z"}
	]}`)}
	got, err := newTestClient(t, rec).WaitingRun(context.Background(), "gastown", "gastown")
	require.NoError(t, err)
	assert.True(t, got.Waiting)
	assert.Equal(t, int64(41), got.ID)
	assert.Equal(t, "2026-10-05T11:20:00Z", got.Since.UTC().Format(time.RFC3339))
	assert.Equal(t, "/api/v1/repos/gastown/gastown/actions/runs", rec.req.URL.Path)
	assert.Equal(t, []string{"waiting", "blocked"}, rec.req.URL.Query()["status"])
}

// TestWaitingRunEmptyQueueIsNoWait: an empty queue is not a failure, it is
// nothing waiting — the state the field reads green on.
func TestWaitingRunEmptyQueueIsNoWait(t *testing.T) {
	t.Parallel()
	rec := &recorder{body: []byte(`{"workflow_runs":[],"total_count":0}`)}
	got, err := newTestClient(t, rec).WaitingRun(context.Background(), "gastown", "gastown")
	require.NoError(t, err)
	assert.False(t, got.Waiting)
}

// TestWaitingRunUnreadableCreatedIsAnError: an age the probe cannot read is
// not evidence about the queue, so it is an error rather than a verdict
// (gt-fn9e6.56).
func TestWaitingRunUnreadableCreatedIsAnError(t *testing.T) {
	t.Parallel()
	rec := &recorder{body: []byte(`{"workflow_runs":[{"id":7,"status":"waiting","created":"yesterday"}]}`)}
	_, err := newTestClient(t, rec).WaitingRun(context.Background(), "gastown", "gastown")
	require.Error(t, err)
	assert.ErrorContains(t, err, "run 7")
}

// TestWaitingRunForbiddenIsAnError: a run list the token cannot read is an
// error, so the probe reports an unanswerable question rather than an empty
// queue (gt-fn9e6.56).
func TestWaitingRunForbiddenIsAnError(t *testing.T) {
	t.Parallel()
	rec := &recorder{status: http.StatusForbidden, body: []byte(`{"message":"user should be the owner of the repo"}`)}
	_, err := newTestClient(t, rec).WaitingRun(context.Background(), "gastown", "gastown")
	var apiErr *APIError
	require.Error(t, err)
	assert.True(t, errors.As(err, &apiErr))
	assert.Equal(t, http.StatusForbidden, apiErr.StatusCode)
}

// queueClient answers a run list the way Forgejo does: the runs in its queued and
// running bodies that the query's status and workflow name, in list order, cut
// to its limit. runningStatus and finishedStatus, when set, fail the read of the
// runs in flight and the read of the finished runs.
type queueClient struct {
	queued         string
	running        string
	runningStatus  int
	finishedStatus int
	queries        []url.Values
	finished       []url.Values
}

func (q *queueClient) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	query := req.URL.Query()
	if query.Get("workflow_id") != "" {
		q.finished = append(q.finished, query)
	} else {
		q.queries = append(q.queries, query)
	}
	statuses := query["status"]
	switch {
	case slices.Equal(statuses, []string{RunStatusRunning}) && q.runningStatus != 0:
		w.WriteHeader(q.runningStatus)
		return
	case slices.Equal(statuses, finishedRunStatuses) && q.finishedStatus != 0:
		w.WriteHeader(q.finishedStatus)
		return
	}
	limit, _ := strconv.Atoi(query.Get("limit"))
	workflow := query.Get("workflow_id")
	out := []ActionRun{}
	for _, body := range []string{q.queued, q.running} {
		if body == "" {
			continue
		}
		var list RunList
		if err := json.Unmarshal([]byte(body), &list); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		for _, run := range list.Runs {
			if limit > 0 && len(out) == limit {
				break
			}
			if (len(statuses) == 0 || slices.Contains(statuses, run.Status)) &&
				(workflow == "" || path.Base(workflow) == path.Base(run.WorkflowID)) {
				out = append(out, run)
			}
		}
	}
	body, err := json.Marshal(RunList{Runs: out})
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(body)
}

// deployQueued and gateQueued are the queued runs the deploy-group tests share.
const (
	deployQueued = `{"id":37937,"status":"waiting","workflow_id":".forgejo/workflows/deploy.yml","created":"2026-10-05T11:50:00Z","started":"0001-01-01T00:00:00Z"}`
	gateQueued   = `{"id":37935,"status":"waiting","workflow_id":"gate.yml","created":"2026-10-05T11:55:00Z","started":"0001-01-01T00:00:00Z"}`
)

// runList is a run list body holding runs.
func runList(runs ...string) string {
	return `{"workflow_runs":[` + strings.Join(runs, ",") + `]}`
}

// pageOf is n runs of one status and workflow, started and stopped long before
// the deploy window: the page a busy repository lists, ids newest first.
func pageOf(n int, status, workflow string) []string {
	runs := make([]string, 0, n)
	for i := range n {
		runs = append(runs, fmt.Sprintf(`{"id":%d,"status":%q,"workflow_id":%q,"created":"2026-10-05T10:00:00Z","started":"2026-10-05T10:00:00Z","stopped":"2026-10-05T10:05:00Z"}`, 1000+n-1-i, status, workflow))
	}
	return runs
}

// deployQueueCtx carries a fixed clock for the deploy-group queue tests.
func deployQueueCtx() context.Context {
	now := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	return context.WithValue(context.Background(), healthNowKey{}, func() time.Time { return now })
}

// TestWaitingRunDeployGroupQueue: a queued deploy-group run behind a
// deploy-group run that started under 30 minutes ago is not counted as waiting,
// behind one that started 30 minutes or more ago it is counted from creation,
// and a queued gate.yml run is still counted (gt-mr8n4n).
func TestWaitingRunDeployGroupQueue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		queued    []string
		running   string
		wantWait  bool
		wantID    int64
		wantSince string
	}{
		{"deploy queued behind a deploy run started 15 minutes ago", []string{deployQueued},
			`{"workflow_runs":[{"id":37913,"status":"running","workflow_id":"staging.yml","started":"2026-10-05T11:45:00Z"}]}`,
			false, 0, ""},
		{"deploy queued behind a deploy run started exactly 30 minutes ago", []string{deployQueued},
			`{"workflow_runs":[{"id":37913,"status":"running","workflow_id":"staging.yml","started":"2026-10-05T11:30:00Z"}]}`,
			true, 37937, "2026-10-05T11:50:00Z"},
		{"deploy queued behind a deploy run started 45 minutes ago", []string{deployQueued},
			`{"workflow_runs":[{"id":37913,"status":"running","workflow_id":"deploy.yml","started":"2026-10-05T11:15:00Z"}]}`,
			true, 37937, "2026-10-05T11:50:00Z"},
		{"deploy and gate queued behind a deploy run started 15 minutes ago", []string{deployQueued, gateQueued},
			`{"workflow_runs":[{"id":37913,"status":"running","workflow_id":"staging.yml","started":"2026-10-05T11:45:00Z"}]}`,
			true, 37935, "2026-10-05T11:55:00Z"},
		{"deploy queued behind a gate run started 15 minutes ago", []string{deployQueued},
			`{"workflow_runs":[{"id":37913,"status":"running","workflow_id":"gate.yml","started":"2026-10-05T11:45:00Z"}]}`,
			true, 37937, "2026-10-05T11:50:00Z"},
		{"deploy queued behind a waiting health run started 15 minutes ago", []string{deployQueued},
			`{"workflow_runs":[{"id":38911,"status":"waiting","workflow_id":"health.yml","started":"2026-10-05T11:45:00Z"}]}`,
			false, 0, ""},
		{"deploy queued behind a blocked health run started 15 minutes ago", []string{deployQueued},
			`{"workflow_runs":[{"id":38911,"status":"blocked","workflow_id":"health.yml","started":"2026-10-05T11:45:00Z"}]}`,
			false, 0, ""},
		{"deploy queued behind a waiting health run started 30 minutes ago", []string{deployQueued},
			`{"workflow_runs":[{"id":38911,"status":"waiting","workflow_id":"health.yml","started":"2026-10-05T11:30:00Z"}]}`,
			true, 37937, "2026-10-05T11:50:00Z"},
		{"deploy queued behind a blocked health run started 45 minutes ago", []string{deployQueued},
			`{"workflow_runs":[{"id":38911,"status":"blocked","workflow_id":"health.yml","started":"2026-10-05T11:15:00Z"}]}`,
			true, 37937, "2026-10-05T11:50:00Z"},
		{"deploy queued behind a waiting gate run started 15 minutes ago", []string{deployQueued},
			`{"workflow_runs":[{"id":37913,"status":"waiting","workflow_id":"gate.yml","started":"2026-10-05T11:45:00Z"}]}`,
			true, 37937, "2026-10-05T11:50:00Z"},
		{"deploy queued behind a blocked deploy run with no start time", []string{deployQueued},
			`{"workflow_runs":[{"id":37913,"status":"blocked","workflow_id":"deploy.yml","created":"2026-10-05T11:55:00Z","started":"0001-01-01T00:00:00Z"}]}`,
			true, 37937, "2026-10-05T11:50:00Z"},
		{"deploy queued after a cancelled deploy run stopped later than it was created", []string{deployQueued},
			`{"workflow_runs":[{"id":37912,"status":"cancelled","workflow_id":"deploy.yml","stopped":"2026-10-05T11:58:00Z"}]}`,
			true, 37937, "2026-10-05T11:58:00Z"},
		{"deploy queued after a success deploy run stopped before it was created", []string{deployQueued},
			`{"workflow_runs":[{"id":37912,"status":"success","workflow_id":"deploy.yml","stopped":"2026-10-05T11:40:00Z"}]}`,
			true, 37937, "2026-10-05T11:50:00Z"},
		{"deploy queued after a failed gate run stopped later than it was created", []string{deployQueued},
			`{"workflow_runs":[{"id":37912,"status":"failure","workflow_id":"gate.yml","stopped":"2026-10-05T11:58:00Z"}]}`,
			true, 37937, "2026-10-05T11:50:00Z"},
		{"a queued gate run behind a deploy run in flight keeps its creation time", []string{deployQueued, gateQueued},
			`{"workflow_runs":[{"id":37913,"status":"running","workflow_id":"staging.yml","started":"2026-10-05T11:45:00Z"},{"id":37912,"status":"failure","workflow_id":"deploy.yml","stopped":"2026-10-05T11:58:00Z"}]}`,
			true, 37935, "2026-10-05T11:55:00Z"},
		{"a queued gate run is older than a queued deploy run aged to a finished deploy run's stop", []string{deployQueued, gateQueued},
			`{"workflow_runs":[{"id":37912,"status":"success","workflow_id":"deploy.yml","stopped":"2026-10-05T11:58:00Z"}]}`,
			true, 37935, "2026-10-05T11:55:00Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := &queueClient{
				queued:  `{"workflow_runs":[` + strings.Join(tc.queued, ",") + `]}`,
				running: tc.running,
			}
			got, err := newTestClient(t, h).WaitingRun(deployQueueCtx(), "gastown", "gastown")
			require.NoError(t, err)
			assert.Equal(t, tc.wantWait, got.Waiting)
			assert.Equal(t, tc.wantID, got.ID)
			if tc.wantWait {
				assert.Equal(t, tc.wantSince, got.Since.UTC().Format(time.RFC3339))
			} else {
				assert.True(t, got.Since.IsZero())
			}
			// The waiting read and the runs in flight; the finished reads are in h.finished.
			require.Len(t, h.queries, 2)
			for _, q := range slices.Concat(h.queries, h.finished) {
				assert.Equal(t, "1", q.Get("page"), "every run list carries a page parameter")
			}
		})
	}
}

// TestWaitingRunFinishedReadsOnlyWhenADeployRunIsCounted: five finished-run reads
// (one per deploy workflow) only when a queued deploy-group run is counted (gt-akmp9r).
func TestWaitingRunFinishedReadsOnlyWhenADeployRunIsCounted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		queued       string
		running      string
		wantFinished int
	}{
		{"a queued deploy run is counted", runList(deployQueued), "", 5},
		{"a queued deploy run is hidden by a deploy run started 15 minutes ago", runList(deployQueued),
			`{"workflow_runs":[{"id":37913,"status":"running","workflow_id":"staging.yml","started":"2026-10-05T11:45:00Z"}]}`, 0},
		{"no deploy run is queued", runList(gateQueued), "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := &queueClient{queued: tc.queued, running: tc.running}
			_, err := newTestClient(t, h).WaitingRun(deployQueueCtx(), "gastown", "gastown")
			require.NoError(t, err)
			assert.Len(t, h.finished, tc.wantFinished)
		})
	}
}

// TestWaitingRunRunningReadFailureIsAnError: a failed read of the runs in
// flight is an error, not a queue verdict (gt-mr8n4n).
func TestWaitingRunRunningReadFailureIsAnError(t *testing.T) {
	t.Parallel()
	h := &queueClient{
		queued:        `{"workflow_runs":[{"id":37937,"status":"waiting","workflow_id":"deploy.yml","created":"2026-10-05T11:50:00Z","started":"0001-01-01T00:00:00Z"}]}`,
		runningStatus: http.StatusForbidden,
	}
	_, err := newTestClient(t, h).WaitingRun(deployQueueCtx(), "gastown", "gastown")
	var apiErr *APIError
	require.Error(t, err)
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusForbidden, apiErr.StatusCode)
}

// TestWaitingRunFinishedRunsErrorsAreErrors: a failed finished-runs read or an
// unreadable stop is an error, not a queue aged from creation (gt-akmp9r).
func TestWaitingRunFinishedRunsErrorsAreErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, running  string
		finishedStatus int
	}{
		{"a failed read", "", http.StatusInternalServerError},
		{"an unreadable stop", runList(`{"id":37912,"status":"success","workflow_id":"deploy.yml","stopped":"yesterday"}`), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := &queueClient{queued: runList(deployQueued), running: tc.running, finishedStatus: tc.finishedStatus}
			_, err := newTestClient(t, h).WaitingRun(deployQueueCtx(), "gastown", "gastown")
			require.Error(t, err)
		})
	}
}

// TestWaitingRunFinishedPageNotNewestFirstIsAnError: Forgejo's run list does not
// document an order, so a finished page whose run ids are not strictly descending
// may hide a newer stop behind an older run and is refused (gt-akmp9r).
func TestWaitingRunFinishedPageNotNewestFirstIsAnError(t *testing.T) {
	t.Parallel()
	h := &queueClient{queued: runList(deployQueued), running: runList(
		`{"id":37912,"status":"success","workflow_id":"deploy.yml","stopped":"2026-10-05T11:58:00Z"}`,
		`{"id":37913,"status":"failure","workflow_id":"deploy.yml","stopped":"2026-10-05T11:57:00Z"}`,
	)}
	_, err := newTestClient(t, h).WaitingRun(deployQueueCtx(), "gastown", "gastown")
	require.Error(t, err)
	assert.ErrorContains(t, err, "not newest first")
}

// TestWaitingRunFinishedGateRunsDoNotHideTheRunningDeployRun: a page of finished
// gate runs ahead of a deploy run running 15 minutes does not push that run off
// the runs-in-flight read, so the queued deploy run is not counted (gt-akmp9r).
func TestWaitingRunFinishedGateRunsDoNotHideTheRunningDeployRun(t *testing.T) {
	t.Parallel()
	running := append(pageOf(holdRunPage, RunStatusSuccess, "gate.yml"),
		`{"id":37913,"status":"running","workflow_id":"staging.yml","started":"2026-10-05T11:45:00Z"}`)
	h := &queueClient{queued: runList(deployQueued), running: runList(running...)}
	got, err := newTestClient(t, h).WaitingRun(deployQueueCtx(), "gastown", "gastown")
	require.NoError(t, err)
	assert.False(t, got.Waiting, "a queued deploy run behind a deploy run started 15 minutes ago is not waiting")
}

// TestWaitingRunFullInFlightPageIsAnError: a full page of runs in flight may hold
// a deploy run past it, so WaitingRun refuses it rather than read a shorter list
// (gt-akmp9r).
func TestWaitingRunFullInFlightPageIsAnError(t *testing.T) {
	t.Parallel()
	h := &queueClient{queued: runList(deployQueued), running: runList(pageOf(holdRunPage, RunStatusRunning, "gate.yml")...)}
	_, err := newTestClient(t, h).WaitingRun(deployQueueCtx(), "gastown", "gastown")
	require.Error(t, err)
}

// TestWaitingRunFullWaitingPageIsAnError: a full page of waiting or blocked runs
// may hold a started deploy run past it, so WaitingRun refuses it rather than
// read a shorter list (gt-yr2hvw).
func TestWaitingRunFullWaitingPageIsAnError(t *testing.T) {
	t.Parallel()
	queued := append([]string{deployQueued}, pageOf(waitRunPage-1, RunStatusWaiting, "gate.yml")...)
	h := &queueClient{queued: runList(queued...)}
	_, err := newTestClient(t, h).WaitingRun(deployQueueCtx(), "gastown", "gastown")
	require.Error(t, err)
	assert.ErrorContains(t, err, "fill the page")
}

// TestWaitingRunFullFinishedPageIsNotAnError: the group runs one run at a time, so
// a full page of one deploy workflow's finished runs is expected, and only its
// newest stop is used (gt-akmp9r).
func TestWaitingRunFullFinishedPageIsNotAnError(t *testing.T) {
	t.Parallel()
	finished := append([]string{`{"id":37912,"status":"success","workflow_id":"deploy.yml","stopped":"2026-10-05T11:58:00Z"}`},
		pageOf(finishedRunPage-1, RunStatusSuccess, "deploy.yml")...)
	h := &queueClient{queued: runList(deployQueued), running: runList(finished...)}
	got, err := newTestClient(t, h).WaitingRun(deployQueueCtx(), "gastown", "gastown")
	require.NoError(t, err)
	assert.True(t, got.Waiting)
	assert.Equal(t, "2026-10-05T11:58:00Z", got.Since.UTC().Format(time.RFC3339))
}

// holdClient answers a run-holder read's two calls, the run list and that
// run's jobs, each from its own body.
type holdClient struct {
	runs       string
	jobs       string
	jobsStatus int
	// paths is every path asked, in order.
	paths []string
	// query is the run list's query.
	query url.Values
}

func (h *holdClient) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	h.paths = append(h.paths, req.URL.Path)
	switch {
	case strings.HasSuffix(req.URL.Path, "/jobs"):
		if h.jobsStatus != 0 {
			w.WriteHeader(h.jobsStatus)
		}
		_, _ = w.Write([]byte(h.jobs))
	case strings.HasSuffix(req.URL.Path, "/actions/runs"):
		h.query = req.URL.Query()
		_, _ = w.Write([]byte(h.runs))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// TestHoldingRunReadsTheRunInFlightLongestAndItsJob: the runner is held by the
// run that has occupied it longest — the one later runs queue behind — and the
// job holding it is the one a runner is running (gt-koxwa).
func TestHoldingRunReadsTheRunInFlightLongestAndItsJob(t *testing.T) {
	t.Parallel()
	h := &holdClient{
		runs: `{"workflow_runs":[
			{"id":43,"index_in_repo":8,"status":"running","workflow_id":".forgejo/workflows/staging.yml","prettyref":"main","html_url":"https://forgejo.test/gastown/gastown/actions/runs/43","started":"2026-10-05T11:50:00Z"},
			{"id":42,"index_in_repo":7,"status":"running","workflow_id":".forgejo/workflows/staging.yml","prettyref":"main","html_url":"https://forgejo.test/gastown/gastown/actions/runs/42","started":"2026-10-05T11:33:22Z"},
			{"id":41,"index_in_repo":6,"status":"failure","workflow_id":"gate.yml","prettyref":"main","started":"2026-10-05T11:00:00Z"}
		]}`,
		jobs: `[{"id":311,"run_id":42,"name":"build","status":"running"},{"id":312,"run_id":42,"name":"deploy","status":"waiting"}]`,
	}
	got, err := newTestClient(t, h).HoldingRun(context.Background(), "gastown", "gastown")
	require.NoError(t, err)
	assert.True(t, got.Found)
	assert.Equal(t, int64(42), got.Run.ID)
	assert.Equal(t, int64(7), got.Run.Index)
	assert.Equal(t, "main", got.Run.PrettyRef)
	assert.Equal(t, ".forgejo/workflows/staging.yml", got.Run.WorkflowID)
	assert.Equal(t, "https://forgejo.test/gastown/gastown/actions/runs/42", got.Run.HTMLURL)
	assert.Equal(t, "build", got.Job.Name)
	assert.Equal(t, []string{
		"/api/v1/repos/gastown/gastown/actions/runs",
		"/api/v1/repos/gastown/gastown/actions/runs/42/jobs",
	}, h.paths)
	assert.Equal(t, []string{RunStatusRunning}, h.query["status"])
}

// TestHoldingRunNothingInFlightIsNoHolder: a repository with no run in flight
// holds no runner, and the read stops at the run list (gt-koxwa).
func TestHoldingRunNothingInFlightIsNoHolder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, runs string }{
		{name: "an empty queue", runs: `{"workflow_runs":[],"total_count":0}`},
		{name: "a run the list calls in flight with no start", runs: `{"workflow_runs":[{"id":42,"status":"running","started":"0001-01-01T00:00:00Z"}]}`},
		{name: "a finished run an instance that ignores the filter hands back", runs: `{"workflow_runs":[{"id":42,"status":"success","started":"2026-10-05T11:33:22Z"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := &holdClient{runs: tc.runs}
			got, err := newTestClient(t, h).HoldingRun(context.Background(), "gastown", "gastown")
			require.NoError(t, err)
			assert.False(t, got.Found)
			assert.Equal(t, []string{"/api/v1/repos/gastown/gastown/actions/runs"}, h.paths)
		})
	}
}

// TestHoldingRunUnreadableJobsIsAnError: a run whose jobs cannot be read
// cannot be named with the job holding the runner, so the read fails rather
// than handing back a run whose holder is unknown (gt-koxwa).
func TestHoldingRunUnreadableJobsIsAnError(t *testing.T) {
	t.Parallel()
	h := &holdClient{
		runs:       `{"workflow_runs":[{"id":42,"status":"running","started":"2026-10-05T11:33:22Z"}]}`,
		jobsStatus: http.StatusInternalServerError,
	}
	_, err := newTestClient(t, h).HoldingRun(context.Background(), "gastown", "gastown")
	require.Error(t, err)
}
