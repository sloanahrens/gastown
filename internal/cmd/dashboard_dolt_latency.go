package cmd

import (
	"context"
	"errors"
	"time"

	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/townhealth"
	"github.com/steveyegge/gastown/internal/townstatus"
)

// The Dolt panel's latency section draws the ping the daemon already records in
// the town's health report (gt-oycddr). It opens no connection of its own, so it
// reads no credential and is never refused by the server.

// errNoDoltLatencyTownRoot is returned when the read's context carries no town
// root, so there is no health report to read.
var errNoDoltLatencyTownRoot = errors.New("the read's context carries no town root")

// readDoltLatency draws the section from the town's health report as of now. A
// report that cannot be read is the section's error.
func readDoltLatency(ctx context.Context, now time.Time) (dashboard.DoltSection, error) {
	root, ok := doltTownRoot(ctx)
	if !ok {
		return dashboard.DoltSection{}, errNoDoltLatencyTownRoot
	}
	r, err := townhealth.Read(root)
	if err != nil {
		return dashboard.DoltSection{}, err
	}
	return dashboard.DoltLatencyFromHealth(r, now, townstatus.HealthStaleAfter(root))
}

func init() {
	registerDoltSection("latency", readDoltLatency)
}
