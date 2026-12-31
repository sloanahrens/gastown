package daemon

import (
	"context"
	"fmt"
	"strings"

	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/landworker"
)

// postLandIntegrationWorkflowID is the workflow that runs the integration suite
// on a landed commit. Its newest run on that commit holds the log the daemon reads.
const postLandIntegrationWorkflowID = "post-land-integration.yml"

// postLandIntegrationLogAPI is the part of the Forgejo client the integration
// log read uses; *forgejo.Client has each method.
type postLandIntegrationLogAPI interface {
	ListRuns(ctx context.Context, owner, repo string, f forgejo.RunFilter) (*forgejo.RunList, error)
	ListRunJobs(ctx context.Context, owner, repo string, runID int64) ([]forgejo.ActionRunJob, error)
	JobLogs(ctx context.Context, owner, repo string, jobID int64) (string, error)
}

// postLandIntegrationLog returns the reader of a landed commit's integration log:
// the newest run of that commit, with each job's log joined in API order. A
// failing step is an error naming the commit and the step, and returns no log.
func postLandIntegrationLog(api postLandIntegrationLogAPI, owner, repo string) func(ctx context.Context, pl landworker.PostLand) (string, error) {
	return func(ctx context.Context, pl landworker.PostLand) (string, error) {
		list, err := api.ListRuns(ctx, owner, repo, forgejo.RunFilter{HeadSHA: pl.Commit, WorkflowID: postLandIntegrationWorkflowID})
		if err != nil {
			return "", fmt.Errorf("listing the %s runs of %s: %w", postLandIntegrationWorkflowID, pl.Commit, err)
		}
		if list == nil {
			return "", fmt.Errorf("listing the %s runs of %s: the client returned no list", postLandIntegrationWorkflowID, pl.Commit)
		}
		if len(list.Runs) == 0 {
			return "", fmt.Errorf("finding the %s run of %s: no run", postLandIntegrationWorkflowID, pl.Commit)
		}
		if list.TotalCount > len(list.Runs) {
			return "", fmt.Errorf("finding the %s run of %s: %d runs, more than the one page read", postLandIntegrationWorkflowID, pl.Commit, list.TotalCount)
		}
		newest := list.Runs[0]
		for _, run := range list.Runs[1:] {
			if run.ID > newest.ID {
				newest = run
			}
		}
		return postLandIntegrationRunLog(ctx, api, owner, repo, newest.ID, pl.Commit)
	}
}

// postLandIntegrationRunLog reads the log of one integration run: each job's
// log joined in API order. A failing step is an error naming the commit and
// the step, and returns no log.
func postLandIntegrationRunLog(ctx context.Context, api postLandIntegrationLogAPI, owner, repo string, runID int64, commit string) (string, error) {
	jobs, err := api.ListRunJobs(ctx, owner, repo, runID)
	if err != nil {
		return "", fmt.Errorf("listing the jobs of run %d of %s: %w", runID, commit, err)
	}
	if len(jobs) == 0 {
		return "", fmt.Errorf("listing the jobs of run %d of %s: no job", runID, commit)
	}
	var out strings.Builder
	for _, job := range jobs {
		log, err := api.JobLogs(ctx, owner, repo, job.ID)
		if err != nil {
			return "", fmt.Errorf("reading the log of job %s of run %d of %s: %w", job.Name, runID, commit, err)
		}
		fmt.Fprintf(&out, "== job %s ==\n%s\n", job.Name, log)
	}
	return out.String(), nil
}
