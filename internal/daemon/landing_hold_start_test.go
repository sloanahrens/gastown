package daemon

import (
	"context"
	"testing"
)

// canceledDaemonCtx gives a fixture daemon a context that is already done, so
// startLandingWorkers' manager goroutine returns at once. The landing_worker
// patrol is opt-in and the fixture leaves it unconfigured, so the manager
// starts no worker either way.
func canceledDaemonCtx() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// TestStartLandingWorkersTakesTheHoldFileFirst pins the start-up read of the
// overseer's landing.hold file (gt-a5ys86): startLandingWorkers has taken the
// file's hold by the time it returns, so a worker's first pass — which runs as
// its loop starts, before any heartbeat — is refused while the file stands.
func TestStartLandingWorkersTakesTheHoldFileFirst(t *testing.T) {
	t.Parallel()
	d, _ := landingHoldFileDaemon(t)
	writeLandingHoldFile(t, d, "overseer: drain the queue\n")
	d.ctx = canceledDaemonCtx()

	d.startLandingWorkers()

	if !d.landingHolds.heldBy(landingHoldFileHold) {
		t.Fatal("startLandingWorkers returned without landing.hold's hold taken; a worker's first pass would start")
	}
	if d.beginLandingPass() {
		t.Error("a landing pass started after startLandingWorkers returned with landing.hold present")
	}
}

// TestStartLandingWorkersLeavesAQuietTownFree: a start with no landing.hold
// under the town root takes no hold, so the workers still run their first pass
// at once (gt-a5ys86).
func TestStartLandingWorkersLeavesAQuietTownFree(t *testing.T) {
	t.Parallel()
	d, _ := landingHoldFileDaemon(t)
	d.ctx = canceledDaemonCtx()

	d.startLandingWorkers()

	if d.landingHolds.held() {
		t.Fatal("startLandingWorkers took a landing hold with no landing.hold file present")
	}
	if !d.beginLandingPass() {
		t.Error("a landing pass was refused with no landing.hold file present")
	}
}
