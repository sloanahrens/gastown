package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/tracker/client"
)

// errTrackerWaitStopped is the cause of a tracker wait whose pause ended; that wait never returns nil.
var errTrackerWaitStopped = errors.New("tracker wait stopped")

// trackerWaitNeeded reports whether any route in the town's route table names
// the tracker backend, so the daemon start waits for it. A table that cannot
// be read logs its error once and returns true: an unreadable table never
// reads as no tracker.
func trackerWaitNeeded(townRoot string, logf func(string, ...any)) bool {
	routes, err := beads.LoadRoutes(beads.GetTownBeadsPath(townRoot))
	if err != nil {
		logf("daemon: reading the town route table to decide whether to wait for the tracker: %v", err)
		return true
	}
	for _, r := range routes {
		if r.BackendName() == beads.BackendTracker {
			return true
		}
	}
	return false
}

// waitForTracker calls ready until it returns nil, pausing interval between failed
// probes. Once bound has passed on clk, it returns the last probe error wrapped.
func waitForTracker(ctx context.Context, clk clockwork.Clock, ready func(context.Context) error, pause func(context.Context, time.Duration) bool, bound, interval time.Duration) error {
	start := clk.Now()
	for {
		err := ready(ctx)
		if err == nil {
			return nil
		}
		if clk.Since(start) >= bound {
			return fmt.Errorf("tracker not ready within %s: %w", bound, err)
		}
		if !pause(ctx, interval) {
			return fmt.Errorf("%w: last probe: %w", errTrackerWaitStopped, err)
		}
	}
}

// trackerReadyTimeout bounds one readiness probe of the tracker.
const trackerReadyTimeout = 5 * time.Second

// trackerReadyFromEnv returns the production readiness probe for the tracker
// wait: it asks the tracker named by the environment whether it is ready,
// through hc when non-nil. A client that cannot be built, a Readyz error and
// any status other than "ready" are errors; none carries the token or the URL
// userinfo.
func trackerReadyFromEnv(getenv func(string) string, hc *http.Client) func(context.Context) error {
	cfg := client.FromEnv(getenv)
	cfg.Timeout = trackerReadyTimeout
	cfg.HTTP = hc
	c, err := trackerReadyClient(cfg)
	if err != nil {
		return func(context.Context) error { return err }
	}
	return func(ctx context.Context) error {
		st, err := c.Readyz(ctx)
		if err != nil {
			return fmt.Errorf("tracker readiness: %w", err)
		}
		if st.Status != "ready" {
			return fmt.Errorf("tracker readiness: status %q, want ready", st.Status)
		}
		return nil
	}
}

// trackerReadyClient builds the probe's client and refuses a base URL carrying
// userinfo before client.New can echo it in an error.
func trackerReadyClient(cfg client.Config) (*client.Client, error) {
	u, err := url.Parse(cfg.BaseURL)
	if err != nil {
		return nil, errors.New("tracker readiness: TRACKER_URL is not a valid URL")
	}
	if u.User != nil {
		return nil, errors.New("tracker readiness: TRACKER_URL must not carry userinfo; use TRACKER_TOKEN or TRACKER_TOKEN_FILE")
	}
	c, err := client.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("tracker readiness: %w", err)
	}
	return c, nil
}

// trackerStartWaitBound and trackerStartWaitInterval bound the start wait and the pause between probes.
const trackerStartWaitBound = 2 * time.Minute
const trackerStartWaitInterval = 2 * time.Second

// waitForTrackerAtStart waits, bounded, for the tracker when a town route puts
// a rig on it, before any background work starts. A ready tracker clears the
// start-wait alert, a passed bound raises one HIGH alert, a stopped wait neither.
func (d *Daemon) waitForTrackerAtStart() {
	if !trackerWaitNeeded(d.config.TownRoot, d.logger.Printf) {
		return
	}
	ready := d.trackerReadyFn
	if ready == nil {
		ready = trackerReadyFromEnv(d.env, nil)
	}
	clk := d.clk()
	err := waitForTracker(d.ctx, clk, ready, pauseOnClock(clk), trackerStartWaitBound, trackerStartWaitInterval)
	if err == nil {
		d.logger.Printf("tracker start wait: ready")
		d.clearAlerts("tracker answered ready at start", "tracker-start-wait")
		return
	}
	if !errors.Is(err, errTrackerWaitStopped) {
		d.escalateAlert("tracker-start-wait", "tracker_start", err.Error())
	}
}

// pauseOnClock returns a pause that waits on clk, and reports false if ctx ends first.
func pauseOnClock(clk clockwork.Clock) func(context.Context, time.Duration) bool {
	return func(ctx context.Context, wait time.Duration) bool {
		timer := clk.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-timer.Chan():
			return true
		case <-ctx.Done():
			return false
		}
	}
}
