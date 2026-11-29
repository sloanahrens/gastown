package imagelog

import "fmt"

// FromLog fills in the layers and times of one images run's record from its
// job log: run holds the run's own fields, and the record comes back as run
// with them. A log that a parser refuses is that parser's error, wrapped, and
// no record.
func FromLog(run Record, log string) (Record, error) {
	layers, err := ParseLayers(log)
	if err != nil {
		return Record{}, fmt.Errorf("run %d: %w", run.RunID, err)
	}
	times, err := JobTimes(log)
	if err != nil {
		return Record{}, fmt.Errorf("run %d: %w", run.RunID, err)
	}
	builds, err := BuildTimes(log)
	if err != nil {
		return Record{}, fmt.Errorf("run %d: %w", run.RunID, err)
	}
	run.Layers, run.Times, run.BuildTimes = layers, times, builds
	return run, nil
}
