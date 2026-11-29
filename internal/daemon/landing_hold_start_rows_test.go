package daemon

import (
	"errors"
	"io"
	"testing"
)

// TestStartLandingWorkersHoldFileRows pins the other two answers of the
// start-up landing.hold read (gt-j4sy4p), with the manager's first pass still
// ahead of it: an unreadable file holds, and no file takes no hold.
func TestStartLandingWorkersHoldFileRows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		unreadable bool
		wantHeld   bool
	}{
		{name: "an unreadable file refuses a pass before any heartbeat", unreadable: true, wantHeld: true},
		{name: "no file takes no hold and lets a pass begin", wantHeld: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _ := landingHoldFileDaemon(t)
			if tc.unreadable {
				// The open seam is reached only once stat succeeds, so the file
				// is written and the failure forced on the open (not a directory).
				writeLandingHoldFile(t, d, "overseer: drain the queue\n")
				d.landingHoldOpen = func(string) (io.ReadCloser, error) {
					return nil, errors.New("permission denied")
				}
			}
			d.ctx = canceledDaemonCtx()

			d.startLandingWorkers()

			if got := d.landingHolds.heldBy(landingHoldFileHold); got != tc.wantHeld {
				t.Fatalf("landing.hold hold taken after startLandingWorkers = %v, want %v", got, tc.wantHeld)
			}
			if got, want := d.beginLandingPass(), !tc.wantHeld; got != want {
				t.Errorf("beginLandingPass() = %v after startLandingWorkers, want %v", got, want)
			}
		})
	}
}
