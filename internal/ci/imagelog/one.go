package imagelog

import "context"

// RecordRun reads the log of run's job and returns that run's record: run
// holds the run's own fields, and the layers and times its log parsed to are
// filled in as FromLog fills them. A failed read is an error and no record.
func RecordRun(ctx context.Context, r RunJobLogReader, owner, repo string, run Record) (Record, error) {
	log, err := RunJobLog(ctx, r, owner, repo, run.RunID)
	if err != nil {
		return Record{}, err
	}
	return FromLog(run, log)
}
