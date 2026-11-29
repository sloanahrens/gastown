package imagelog

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/steveyegge/gastown/internal/forgejo"
)

// collectWindow is how many of the newest images runs one collection pass lists before PickRuns chooses from them.
const collectWindow = 50

// CollectReader is the reads Collect makes: ListRuns of internal/forgejo, and the job and log reads of RunJobLogReader.
type CollectReader interface {
	RunJobLogReader
	ListRuns(ctx context.Context, owner, repo string, f forgejo.RunFilter) (*forgejo.RunList, error)
}

// Collect records the finished images runs of owner/repo that l has not seen. It lists the newest images runs,
// picks the ones the ledger lacks with PickRuns, and appends each one's record with AppendRun. A failed list or
// pick returns its error and records nothing. A failed run does not stop the others: every run is tried, and
// their errors are joined and returned.
func Collect(ctx context.Context, r CollectReader, l *Ledger, owner, repo string) error {
	list, err := r.ListRuns(ctx, owner, repo, forgejo.RunFilter{WorkflowID: imagesWorkflowFile, Page: 1, Limit: collectWindow})
	if err != nil {
		return fmt.Errorf("imagelog: list runs of %s/%s: %w", owner, repo, err)
	}
	picked, err := PickRuns(list.Runs, l.Seen)
	if err != nil {
		return fmt.Errorf("imagelog: pick runs of %s/%s: %w", owner, repo, err)
	}
	var errs []error
	for _, run := range picked {
		rec, err := recordOf(run)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if err := AppendRun(ctx, r, l, owner, repo, rec); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// recordOf returns run's own fields as a Record. An unset started time (the run never started) stays the zero time;
// a started time that is not RFC3339 is an error, so the run is left unrecorded and the next pass picks it again.
func recordOf(run forgejo.ActionRun) (Record, error) {
	rec := Record{RunID: run.ID, Commit: run.CommitSHA, Status: run.Status}
	if run.Started == "" {
		return rec, nil
	}
	started, err := time.Parse(time.RFC3339, run.Started)
	if err != nil {
		return Record{}, fmt.Errorf("imagelog: run %d started time: %w", run.ID, err)
	}
	rec.Started = started
	return rec, nil
}
