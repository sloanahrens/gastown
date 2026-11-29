package imagelog

import (
	"fmt"
	"path"
	"sort"

	"github.com/steveyegge/gastown/internal/forgejo"
)

// pickLimit is the most runs one collection pass records.
const pickLimit = 5

// imagesWorkflowFile is the workflow whose runs the ledger records.
const imagesWorkflowFile = "images.yml"

// PickRuns returns the finished images runs that seen reports as not yet
// recorded, newest first, at most pickLimit of them. A run still waiting,
// blocked or running is not picked, and neither is a run of another workflow.
// Forgejo assigns run IDs in creation order, so the highest ID is the newest.
// A seen error returns an error and picks nothing.
func PickRuns(runs []forgejo.ActionRun, seen func(runID int64) (bool, int, error)) ([]forgejo.ActionRun, error) {
	var candidates []forgejo.ActionRun
	for _, r := range runs {
		if path.Base(r.WorkflowID) == imagesWorkflowFile && finished[r.Status] {
			candidates = append(candidates, r)
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].ID > candidates[j].ID })

	var picked []forgejo.ActionRun
	for _, r := range candidates {
		if len(picked) == pickLimit {
			break
		}
		recorded, _, err := seen(r.ID)
		if err != nil {
			return nil, fmt.Errorf("imagelog: check run %d: %w", r.ID, err)
		}
		if !recorded {
			picked = append(picked, r)
		}
	}
	return picked, nil
}

// finished is the set of statuses the dashboard counts as completed; an unknown status is not finished.
var finished = map[string]bool{"success": true, "failure": true, "cancelled": true, "skipped": true} //nolint:misspell // the status the Forgejo API reports
