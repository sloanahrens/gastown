package imagelog

import (
	"context"
	"fmt"
)

// AppendRun records one images run and appends the record to the ledger: RecordRun
// builds it from the run's job log, and Append writes it as one line. A failed
// record or append is an error naming the run, and appends nothing.
func AppendRun(ctx context.Context, r RunJobLogReader, l *Ledger, owner, repo string, run Record) error {
	rec, err := RecordRun(ctx, r, owner, repo, run)
	if err != nil {
		return fmt.Errorf("imagelog: record run %d: %w", run.RunID, err)
	}
	if err = l.Append(rec); err != nil {
		return fmt.Errorf("imagelog: append run %d: %w", run.RunID, err)
	}
	return nil
}
