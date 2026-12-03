package cmd

import "fmt"

// overseerStalledRefusal is the pure decision behind the second working-beat
// refusal: the overseer may not record working or idle while the town is
// stalled, which it is when no polecat seat runs and real work is waiting.
// A negative count is a caller bug, refused rather than read as a stall or an
// empty town. The readers that supply the counts are wired separately.
func overseerStalledRefusal(running, backlog int) error {
	if running < 0 {
		return fmt.Errorf("gt overseer beat: refusing to record working: polecat seat count is negative (%d)", running)
	}
	if backlog < 0 {
		return fmt.Errorf("gt overseer beat: refusing to record working: backlog count is negative (%d)", backlog)
	}
	if running == 0 && backlog > 0 {
		return fmt.Errorf("gt overseer beat: refusing to record working with %d polecat seat(s) running and %d unit(s) of backlog: shape, release or re-sling now",
			running, backlog)
	}
	return nil
}
