package imagelog

import "fmt"

// FromLog fills in the layers and times of one images run's record from its
// job log: run holds the run's own fields, and the record comes back as run
// with them. A log that a parser refuses still gives the run's record, with
// the parser's wrapped error text in Error and no layers or times, so the run
// is still recorded; the returned error is always nil.
func FromLog(run Record, log string) (Record, error) {
	layers, err := ParseLayers(log)
	if err != nil {
		return refused(run, err), nil
	}
	times, err := JobTimes(log)
	if err != nil {
		return refused(run, err), nil
	}
	builds, err := BuildTimes(log)
	if err != nil {
		return refused(run, err), nil
	}
	run.Layers, run.Times, run.BuildTimes = layers, times, builds
	return run, nil
}

// refused gives run with the parser's error text in Error and no layers,
// times or build times.
func refused(run Record, err error) Record {
	run.Layers, run.Times, run.BuildTimes = nil, Times{}, nil
	run.Error = fmt.Sprintf("run %d: %v", run.RunID, err)
	return run
}
