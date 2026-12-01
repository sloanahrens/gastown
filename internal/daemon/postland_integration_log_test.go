package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/landworker"
)

// postLandIntegrationLogTestAPI is a fake of the Forgejo calls the integration
// log read makes; each field is the answer of one call.
type postLandIntegrationLogTestAPI struct {
	runs    *forgejo.RunList
	runsErr error
	jobs    []forgejo.ActionRunJob
	jobsErr error
	logErr  map[int64]error
	filter  forgejo.RunFilter
	runID   int64
}

func (a *postLandIntegrationLogTestAPI) ListRuns(_ context.Context, _, _ string, f forgejo.RunFilter) (*forgejo.RunList, error) {
	a.filter = f
	return a.runs, a.runsErr
}

func (a *postLandIntegrationLogTestAPI) ListRunJobs(_ context.Context, _, _ string, runID int64) ([]forgejo.ActionRunJob, error) {
	a.runID = runID
	return a.jobs, a.jobsErr
}

func (a *postLandIntegrationLogTestAPI) JobLogs(_ context.Context, _, _ string, jobID int64) (string, error) {
	if err := a.logErr[jobID]; err != nil {
		return "", err
	}
	return fmt.Sprintf("LOG %d", jobID), nil
}

func TestPostLandIntegrationLogReadsNewestRunAndJoinsJobLogs(t *testing.T) {
	t.Parallel()
	api := &postLandIntegrationLogTestAPI{
		runs: &forgejo.RunList{Runs: []forgejo.ActionRun{{ID: 5}, {ID: 9}, {ID: 7}}},
		jobs: []forgejo.ActionRunJob{{ID: 21, Name: "build"}, {ID: 22, Name: "integration"}},
	}
	log, err := postLandIntegrationLog(api, "gt", "gastown")(context.Background(), landworker.PostLand{Commit: "abc123"})
	if err != nil {
		t.Fatalf("read of abc123: err = %v", err)
	}
	const want = "== job build ==\nLOG 21\n== job integration ==\nLOG 22\n"
	if log != want {
		t.Fatalf("log = %q, want %q", log, want)
	}
	if api.runID != 9 {
		t.Fatalf("jobs listed for run %d, want the newest run 9", api.runID)
	}
	if api.filter.HeadSHA != "abc123" || api.filter.WorkflowID != postLandIntegrationWorkflowID {
		t.Fatalf("runs filtered by head %q and workflow %q, want abc123 and %s", api.filter.HeadSHA, api.filter.WorkflowID, postLandIntegrationWorkflowID)
	}
}

func TestPostLandIntegrationLogRefusesEachFailingStep(t *testing.T) {
	t.Parallel()
	boom := errors.New("forgejo unreachable")
	run := &forgejo.RunList{Runs: []forgejo.ActionRun{{ID: 7}}}
	job := []forgejo.ActionRunJob{{ID: 21, Name: "integration"}}
	cases := []struct {
		name string
		api  *postLandIntegrationLogTestAPI
		want string
	}{
		{"list error", &postLandIntegrationLogTestAPI{runsErr: boom}, "listing the post-land-integration.yml runs of abc123"},
		{"nil list", &postLandIntegrationLogTestAPI{}, "runs of abc123: the client returned no list"},
		{"no run", &postLandIntegrationLogTestAPI{runs: &forgejo.RunList{}}, "finding the post-land-integration.yml run of abc123: no run"},
		{"more runs than a page", &postLandIntegrationLogTestAPI{runs: &forgejo.RunList{TotalCount: 3, Runs: []forgejo.ActionRun{{ID: 7}}}}, "finding the post-land-integration.yml run of abc123: 3 runs, more than the one page read"},
		{"job list error", &postLandIntegrationLogTestAPI{runs: run, jobsErr: boom}, "listing the jobs of run 7 of abc123"},
		{"no job", &postLandIntegrationLogTestAPI{runs: run}, "jobs of run 7 of abc123: no job"},
		{"log error", &postLandIntegrationLogTestAPI{runs: run, jobs: job, logErr: map[int64]error{21: boom}}, "reading the log of job integration of run 7 of abc123"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log, err := postLandIntegrationLog(tc.api, "gt", "gastown")(context.Background(), landworker.PostLand{Commit: "abc123"})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want an error containing %q", err, tc.want)
			}
			if log != "" {
				t.Fatalf("log = %q on a failing step, want none", log)
			}
		})
	}
}
