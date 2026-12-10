package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/landworker"
)

// postLandFailureLogTestClient is a fake of the Forgejo calls the failure log
// read makes; each field is the answer of one call and records its request.
type postLandFailureLogTestClient struct {
	runs     *forgejo.RunList
	runsErr  error
	jobs     []forgejo.ActionRunJob
	jobsErr  error
	log      string
	logErr   error
	filter   forgejo.RunFilter
	runID    int64
	jobID    int64
	maxBytes int64
}

func (c *postLandFailureLogTestClient) ListRuns(_ context.Context, _, _ string, f forgejo.RunFilter) (*forgejo.RunList, error) {
	c.filter = f
	return c.runs, c.runsErr
}

func (c *postLandFailureLogTestClient) ListRunJobs(_ context.Context, _, _ string, runID int64) ([]forgejo.ActionRunJob, error) {
	c.runID = runID
	return c.jobs, c.jobsErr
}

func (c *postLandFailureLogTestClient) JobLogsTail(_ context.Context, _, _ string, jobID, maxBytes int64) (string, error) {
	c.jobID, c.maxBytes = jobID, maxBytes
	return c.log, c.logErr
}

func TestPostLandFailureLog(t *testing.T) {
	t.Parallel()
	boom := errors.New("forgejo unreachable")
	twoRuns := &forgejo.RunList{Runs: []forgejo.ActionRun{{ID: 5}, {ID: 9}}}
	oneRun := &forgejo.RunList{Runs: []forgejo.ActionRun{{ID: 7}}}
	twoJobs := []forgejo.ActionRunJob{{ID: 1, Name: "lint", Status: "success"}, {ID: 2, Name: "gate", Status: "failure"}}
	cases := []struct {
		name    string
		client  *postLandFailureLogTestClient
		wantLog string
		wantErr string
		wantRun int64
		wantJob int64
	}{
		{"newest run", &postLandFailureLogTestClient{runs: twoRuns, jobs: twoJobs, log: "LOG"}, "LOG", "", 9, 2},
		{"failed job chosen", &postLandFailureLogTestClient{runs: oneRun, jobs: twoJobs, log: "LOG"}, "LOG", "", 7, 2},
		{"nil list", &postLandFailureLogTestClient{}, "", "runs of abc123: no list", 0, 0},
		{"no run", &postLandFailureLogTestClient{runs: &forgejo.RunList{}}, "", "run of abc123: no run", 0, 0},
		{"list fails", &postLandFailureLogTestClient{runsErr: boom}, "", "listing the " + postLandWorkflowID + " runs of abc123", 0, 0},
		{"jobs fail", &postLandFailureLogTestClient{runs: oneRun, jobsErr: boom}, "", "listing the jobs of run 7 of abc123", 0, 0},
		{"no failed job", &postLandFailureLogTestClient{runs: oneRun, jobs: []forgejo.ActionRunJob{{ID: 1, Status: "success"}}}, "", "run 7 of abc123: no failed job", 0, 0},
		{"log fails", &postLandFailureLogTestClient{runs: oneRun, jobs: twoJobs, logErr: boom}, "", "reading the log of job 2 of run 7 of abc123", 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log, err := postLandFailureLog(tc.client, "gt", "gastown")(context.Background(), landworker.PostLand{Commit: "abc123"})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want an error containing %q", err, tc.wantErr)
				}
				if log != "" {
					t.Fatalf("log = %q on a failing read, want none", log)
				}
				return
			}
			if err != nil || log != tc.wantLog {
				t.Fatalf("read = %q, %v; want %q, nil", log, err, tc.wantLog)
			}
			if tc.client.runID != tc.wantRun || tc.client.jobID != tc.wantJob || tc.client.maxBytes != 2<<20 {
				t.Fatalf("read run %d job %d with cap %d, want run %d job %d cap %d",
					tc.client.runID, tc.client.jobID, tc.client.maxBytes, tc.wantRun, tc.wantJob, 2<<20)
			}
			if tc.client.filter.HeadSHA != "abc123" || tc.client.filter.WorkflowID != postLandWorkflowID {
				t.Fatalf("runs filtered by head %q and workflow %q, want abc123 and %s",
					tc.client.filter.HeadSHA, tc.client.filter.WorkflowID, postLandWorkflowID)
			}
		})
	}
}
