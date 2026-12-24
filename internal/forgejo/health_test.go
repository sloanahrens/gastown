package forgejo

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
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

// queueClient answers a filter that includes running with running, else queued.
type queueClient struct {
	queued        string
	running       string
	runningStatus int
	queries       []url.Values
}

func (q *queueClient) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	query := req.URL.Query()
	q.queries = append(q.queries, query)
	if slices.Contains(query["status"], RunStatusRunning) {
		if q.runningStatus != 0 {
			w.WriteHeader(q.runningStatus)
		}
		_, _ = w.Write([]byte(q.running))
		return
	}
	_, _ = w.Write([]byte(q.queued))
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
	deployQueued := `{"id":37937,"status":"waiting","workflow_id":".forgejo/workflows/deploy.yml","created":"2026-10-05T11:50:00Z","started":"0001-01-01T00:00:00Z"}`
	gateQueued := `{"id":37935,"status":"waiting","workflow_id":"gate.yml","created":"2026-10-05T11:55:00Z","started":"0001-01-01T00:00:00Z"}`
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
		{"deploy queued after a cancelled deploy run stopped later than it was created", []string{deployQueued},
			`{"workflow_runs":[{"id":37912,"status":"cancelled","workflow_id":"deploy.yml","stopped":"2026-10-05T11:58:00Z"}]}`, true, 37937, "2026-10-05T11:58:00Z"},
		{"deploy queued after a success deploy run stopped before it was created", []string{deployQueued},
			`{"workflow_runs":[{"id":37912,"status":"success","workflow_id":"deploy.yml","stopped":"2026-10-05T11:40:00Z"}]}`, true, 37937, "2026-10-05T11:50:00Z"},
		{"deploy queued after a failed gate run stopped later than it was created", []string{deployQueued},
			`{"workflow_runs":[{"id":37912,"status":"failure","workflow_id":"gate.yml","stopped":"2026-10-05T11:58:00Z"}]}`, true, 37937, "2026-10-05T11:50:00Z"},
		{"a queued gate run behind a deploy run in flight keeps its creation time", []string{deployQueued, gateQueued},
			`{"workflow_runs":[{"id":37913,"status":"running","workflow_id":"staging.yml","started":"2026-10-05T11:45:00Z"},{"id":37912,"status":"failure","workflow_id":"deploy.yml","stopped":"2026-10-05T11:58:00Z"}]}`, true, 37935, "2026-10-05T11:55:00Z"},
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
			require.Len(t, h.queries, 2)
			for _, q := range h.queries {
				assert.Equal(t, "1", q.Get("page"), "every run list carries a page parameter")
			}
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
// unparseable stop is an error, not a queue aged from creation (gt-akmp9r).
func TestWaitingRunFinishedRunsErrorsAreErrors(t *testing.T) {
	t.Parallel()
	queued := `{"workflow_runs":[{"id":37937,"status":"waiting","workflow_id":"deploy.yml","created":"2026-10-05T11:50:00Z","started":"0001-01-01T00:00:00Z"}]}`
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"a failed read", "", http.StatusInternalServerError},
		{"an unreadable stop", `{"workflow_runs":[{"id":37912,"status":"success","workflow_id":"deploy.yml","stopped":"yesterday"}]}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := &queueClient{queued: queued, running: tc.body, runningStatus: tc.status}
			_, err := newTestClient(t, h).WaitingRun(deployQueueCtx(), "gastown", "gastown")
			require.Error(t, err)
		})
	}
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
