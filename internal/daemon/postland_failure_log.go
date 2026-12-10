package daemon

import (
	"context"
	"fmt"

	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/landworker"
)

// postLandLogClient is the part of the Forgejo client the post-land failure
// log read uses; *forgejo.Client has each method.
type postLandLogClient interface {
	ListRuns(ctx context.Context, owner, repo string, f forgejo.RunFilter) (*forgejo.RunList, error)
	ListRunJobs(ctx context.Context, owner, repo string, runID int64) ([]forgejo.ActionRunJob, error)
	JobLogsTail(ctx context.Context, owner, repo string, jobID, maxBytes int64) (string, error)
}

// postLandFailureLog returns the reader of the newest post-land run's failed job
// log for a landed commit: the run with the greatest id, its first failed job,
// and the tail of that job's log. A read that finds no run, no failed job, a nil
// list, or a failed Forgejo call returns an error naming the commit and no log.
func postLandFailureLog(c postLandLogClient, owner, repo string) func(ctx context.Context, pl landworker.PostLand) (string, error) {
	return func(ctx context.Context, pl landworker.PostLand) (string, error) {
		list, err := c.ListRuns(ctx, owner, repo, forgejo.RunFilter{HeadSHA: pl.Commit, WorkflowID: postLandWorkflowID})
		if err != nil {
			return "", fmt.Errorf("listing the %s runs of %s: %w", postLandWorkflowID, pl.Commit, err)
		}
		if list == nil {
			return "", fmt.Errorf("listing the %s runs of %s: no list", postLandWorkflowID, pl.Commit)
		}
		if len(list.Runs) == 0 {
			return "", fmt.Errorf("finding the %s run of %s: no run", postLandWorkflowID, pl.Commit)
		}
		newest := list.Runs[0]
		for _, run := range list.Runs[1:] {
			if run.ID > newest.ID {
				newest = run
			}
		}
		jobs, err := c.ListRunJobs(ctx, owner, repo, newest.ID)
		if err != nil {
			return "", fmt.Errorf("listing the jobs of run %d of %s: %w", newest.ID, pl.Commit, err)
		}
		for _, job := range jobs {
			if job.Status != string(forgejo.StateFailure) {
				continue
			}
			log, err := c.JobLogsTail(ctx, owner, repo, job.ID, 2<<20)
			if err != nil {
				return "", fmt.Errorf("reading the log of job %d of run %d of %s: %w", job.ID, newest.ID, pl.Commit, err)
			}
			return log, nil
		}
		return "", fmt.Errorf("finding a failed job of run %d of %s: no failed job", newest.ID, pl.Commit)
	}
}
