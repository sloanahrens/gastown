package imagelog

import (
	"context"
	"fmt"
)

// RunJobLogReader is a RunJobReader that also has the JobLogs method of
// internal/forgejo, which RunJobLog reads the log with.
type RunJobLogReader interface {
	RunJobReader
	JobLogs(ctx context.Context, owner, repo string, jobID int64) (string, error)
}

// RunJobLog returns the log text of the job of run runID. A job error from
// RunJob is returned as it is; a failed log read is an error naming the run.
func RunJobLog(ctx context.Context, r RunJobLogReader, owner, repo string, runID int64) (string, error) {
	job, err := RunJob(ctx, r, owner, repo, runID)
	if err != nil {
		return "", err
	}
	log, err := r.JobLogs(ctx, owner, repo, job.ID)
	if err != nil {
		return "", fmt.Errorf("imagelog: read log of run %d: %w", runID, err)
	}
	return log, nil
}
