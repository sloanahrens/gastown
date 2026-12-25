package land

import "time"

// slowQueuePoll is how long the alarm waits before looking again at a run
// whose status is still waiting or blocked for a runner.
const slowQueuePoll = time.Minute

// slowQueued reports whether the run read for a stage past alarm_after is
// still queued for a runner, and the delay until the next look: waiting and
// blocked runs look again in a minute, a running run under After since Started
// looks again when Started is After old, and a read error, a running run with
// zero Started, a run running After or longer, or any other status is not
// queued.
func slowQueued(run CandidateRun, readErr error, after time.Duration, now time.Time) (queued bool, delay time.Duration) {
	if readErr != nil {
		return false, 0
	}
	switch run.Status {
	case "waiting", "blocked":
		return true, slowQueuePoll
	case "running":
		if run.Started.IsZero() || now.Sub(run.Started) >= after {
			return false, 0
		}
		return true, run.Started.Add(after).Sub(now)
	}
	return false, 0
}
