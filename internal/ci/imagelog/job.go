package imagelog

import (
	"context"
	"fmt"

	"github.com/steveyegge/gastown/internal/forgejo"
)

// RunJobReader is the ListRunJobs method of internal/forgejo that RunJob calls.
type RunJobReader interface {
	ListRunJobs(ctx context.Context, owner, repo string, runID int64) ([]forgejo.ActionRunJob, error)
}

// RunJob returns the job of run runID; the images workflow has exactly one.
func RunJob(ctx context.Context, r RunJobReader, owner, repo string, runID int64) (forgejo.ActionRunJob, error) {
	jobs, err := r.ListRunJobs(ctx, owner, repo, runID)
	if err != nil {
		return forgejo.ActionRunJob{}, fmt.Errorf("imagelog: list jobs of run %d: %w", runID, err)
	}
	if len(jobs) == 0 {
		return forgejo.ActionRunJob{}, fmt.Errorf("imagelog: run %d has no job", runID)
	}
	return jobs[0], nil
}
