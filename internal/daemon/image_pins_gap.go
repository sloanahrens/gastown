package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/daemonimage"
	"github.com/steveyegge/gastown/internal/forgejo"
)

// imagesLogAPI is the part of pairReadyAPI the images build's log is read through.
type imagesLogAPI interface {
	ListRuns(ctx context.Context, owner, repo string, f forgejo.RunFilter) (*forgejo.RunList, error)
	ListRunJobs(ctx context.Context, owner, repo string, runID int64) ([]forgejo.ActionRunJob, error)
	JobLogs(ctx context.Context, owner, repo string, jobID int64) (string, error)
}

// imagesBuildGapDirs reads the directories the pin-drift guard named in the newest
// successful images build's log. No note or no run is nil and no error; any other
// failure names the read, so an unread build is never clean.
func imagesBuildGapDirs(ctx context.Context, api imagesLogAPI, owner, repo string) ([]string, error) {
	list, err := api.ListRuns(ctx, owner, repo, forgejo.RunFilter{
		WorkflowID: pairReadyImagesWorkflow, Status: []string{deployRunSucceeded}, Limit: 1,
	})
	if err != nil {
		return nil, fmt.Errorf("listing the images builds for the input list gap: %w", err)
	}
	if list == nil {
		return nil, errors.New("listing the images builds for the input list gap: no answer")
	}
	if len(list.Runs) == 0 {
		return nil, nil
	}
	// A server may ignore the filter, so the run's own status and workflow count too.
	i := slices.IndexFunc(list.Runs, func(r forgejo.ActionRun) bool {
		return r.Status == deployRunSucceeded && r.WorkflowID == pairReadyImagesWorkflow
	})
	if i < 0 {
		return nil, errors.New("listing the images builds for the input list gap: no successful images build")
	}
	jobs, err := api.ListRunJobs(ctx, owner, repo, list.Runs[i].ID)
	if err != nil {
		return nil, fmt.Errorf("reading the images build jobs for the input list gap: %w", err)
	}
	if len(jobs) == 0 {
		return nil, errors.New("reading the images build jobs for the input list gap: the run lists none")
	}
	log, err := api.JobLogs(ctx, owner, repo, jobs[0].ID)
	if err != nil {
		return nil, fmt.Errorf("reading the images build log for the input list gap: %w", err)
	}
	// A built run always prints output, so an empty log is unread, never clean (gt-mm7otm).
	if strings.TrimSpace(log) == "" {
		return nil, errors.New("reading the images build log for the input list gap: the log is empty")
	}
	if !strings.Contains(log, daemonimage.InputListGapNoteMarker) {
		return nil, nil
	}
	dirs, ok := inputGapDirs(log)
	if !ok {
		return nil, errors.New("reading the input list gap note: the directory list does not read back")
	}
	return dirs, nil
}
