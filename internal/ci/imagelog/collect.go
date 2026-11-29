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

// runSuccess is the status of a run the images workflow finished cleanly: only a successful run pushed images, so
// only its log names any to size.
const runSuccess = "success"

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
	return collectRuns(ctx, r, l, owner, repo, func(ctx context.Context, run forgejo.ActionRun) error {
		rec, err := recordOf(run)
		if err != nil {
			return err
		}
		return AppendRun(ctx, r, l, owner, repo, rec)
	})
}

// CollectSized is Collect for the sized ledger: a successful run's record also holds the size of each image its log
// says it pushed, sized through images against the records the ledger held before this pass. The
// records are read once, before the runs are picked. A nil images, or a ledger that cannot be read whole, returns
// its error and records nothing. A run whose log cannot be read is returned and left unrecorded.
func CollectSized(ctx context.Context, r CollectReader, l *Ledger, owner, repo string, images ImageReader) error {
	if images == nil {
		return errors.New("imagelog: no image reader, so no pushed image could be sized")
	}
	earlier, err := earlierRecords(l)
	if err != nil {
		return err
	}
	return collectRuns(ctx, r, l, owner, repo, func(ctx context.Context, run forgejo.ActionRun) error {
		rec, err := recordOf(run)
		if err != nil {
			return err
		}
		// A failed read leaves no log to parse. FromLog answers nil for a log it refuses and records the refusal in
		// rec.Error, so the one error path covers the read.
		log, err := RunJobLog(ctx, r, owner, repo, run.ID)
		if err == nil {
			rec, err = FromLog(rec, log)
		}
		if err != nil {
			return fmt.Errorf("imagelog: record run %d: %w", run.ID, err)
		}
		if rec.Status == runSuccess {
			rec.Images = sizePushed(ctx, images, log, earlier, rec.RunID)
		}
		if err := l.Append(rec); err != nil {
			return fmt.Errorf("imagelog: append run %d: %w", run.ID, err)
		}
		return nil
	})
}

// collectRuns lists the newest images runs of owner/repo, picks the ones l has not seen with PickRuns, and passes
// each picked run to record, which appends that run's record. A failed list or pick returns its error and records
// nothing. A failed run does not stop the others: every run is tried, and their errors are joined and returned.
func collectRuns(ctx context.Context, r CollectReader, l *Ledger, owner, repo string, record func(context.Context, forgejo.ActionRun) error) error {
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
		if err := record(ctx, run); err != nil {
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
