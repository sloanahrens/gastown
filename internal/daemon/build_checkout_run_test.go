package daemon

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
)

// buildCheckoutPodRun runs Run as a pod's daemon on town, with the daemon's full
// build commit answered by fullSHA and its Ensure recorded in rec. It is the
// pod start runPodStart runs, with container mode and the build commit set, so
// Run reaches the start check and ends at its first select. Each opt, when
// given, edits the daemon before Run. It returns Run's error and the daemon log.
func buildCheckoutPodRun(t *testing.T, town string, fullSHA func() (string, error), rec *buildCheckoutEnsureRecord, opts ...func(*Daemon)) (string, error) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(town, "daemon"), 0o755); err != nil {
		t.Fatal(err)
	}
	kv := map[string]string{
		agentconfig.ContainerModeEnv: agentconfig.SupervisorContainer,
		agentconfig.ContainerNameEnv: podSelf.ID,
	}
	var logs bytes.Buffer
	d := &Daemon{
		config:            DefaultConfig(town),
		logger:            log.New(&logs, "", 0),
		getenv:            ownerEnv(kv),
		hostname:          fixtureHostname("gastown-pod"),
		clock:             clockwork.NewFakeClockAt(guardNow),
		ownerProbe:        podProbe(t, podEngine, unreadJob(t)),
		containerMode:     true,
		fullBuildCommitFn: fullSHA,
		buildCheckoutEnsureFn: func(_ context.Context, townRoot, rig, rev string) (string, error) {
			rec.calls++
			rec.townRoot, rec.rig, rec.rev = townRoot, rig, rev
			return rec.checkout, rec.returnErr
		},
	}
	for _, opt := range opts {
		opt(d)
	}
	d.disabledPatrols = map[string]bool{
		"landing_infra":    true,
		"reconciler":       true,
		"resource_sampler": true,
		"spec_dispatch":    true,
	}
	d.seams.heartbeatWork = func(*Daemon, *State, bool) {}
	d.seams.cleanupLegacySockets = func(string) (int, int) { return 0, 0 }
	d.ctx, d.cancel = context.WithCancel(context.Background())
	d.cancel()
	err := d.Run()
	return logs.String(), err
}

// A pod whose full build commit and checkout resolve runs the start check and
// goes on: Run does not refuse, and Ensure is asked once for the daemon's own
// full sha.
func TestBuildCheckoutStartPassesAtTheRun(t *testing.T) {
	t.Parallel()
	town, checkout := buildCheckoutTown(t)
	rec := &buildCheckoutEnsureRecord{checkout: checkout}
	_, err := buildCheckoutPodRun(t, town, func() (string, error) {
		return buildCheckoutTestSHA, nil
	}, rec)
	if err != nil {
		t.Fatalf("Run = %v, want a pod that started", err)
	}
	if rec.calls != 1 || rec.rev != buildCheckoutTestSHA {
		t.Fatalf("Ensure called %d times at rev %q, want once at %q", rec.calls, rec.rev, buildCheckoutTestSHA)
	}
}

// A pod whose build commit is not known in full does not start: Run refuses at
// the start check, before the daemon dispatches anything, and never reaches the
// checkout.
func TestBuildCheckoutStartRefusesTheRunOfAPodWithNoFullSHA(t *testing.T) {
	t.Parallel()
	town, checkout := buildCheckoutTown(t)
	rec := &buildCheckoutEnsureRecord{checkout: checkout}
	_, err := buildCheckoutPodRun(t, town, func() (string, error) {
		return "", errors.New("the binary records no vcs.revision")
	}, rec)
	if err == nil || !strings.Contains(err.Error(), "refusing to start") {
		t.Fatalf("Run = %v, want the start refusal", err)
	}
	if rec.calls != 0 {
		t.Fatalf("Ensure called %d times on a refused start, want none", rec.calls)
	}
}

// TestTrackerStartWait covers ready, never ready, stopped and no-route towns.
func TestTrackerStartWait(t *testing.T) {
	t.Parallel()
	errRefused := errors.New("connect: connection refused")
	const alertKey, noRoute = "tracker-start-wait", `{"prefix":"bd-","path":"beads/mayor/rig"}` + "\n"
	tests := []struct {
		name       string
		routes     string
		advance    time.Duration
		ctxEnd     bool
		wantClear  bool
		wantEsc    bool
		wantProbes int
	}{
		{name: "ready", routes: landingStoreTrackerRoute, wantClear: true, wantProbes: 1},
		{name: "never ready", routes: landingStoreTrackerRoute, advance: trackerStartWaitBound + time.Second, wantEsc: true, wantProbes: 1},
		{name: "no tracker route", routes: noRoute, advance: trackerStartWaitBound},
		{name: "stopped", routes: landingStoreTrackerRoute, ctxEnd: true, wantProbes: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clk := newFixedClock()
			rec := notifyfake.New()
			probes := 0
			d := &Daemon{
				config:   &Config{TownRoot: landingStoreTown(t, tc.routes)},
				logger:   discardLogger,
				clock:    clk,
				notifier: rec,
				ctx:      context.Background(),
				trackerReadyFn: func(context.Context) error {
					probes++
					clk.Advance(tc.advance)
					if tc.wantClear {
						return nil
					}
					return errRefused
				},
			}
			if tc.ctxEnd {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				d.ctx = ctx
			}
			d.waitForTrackerAtStart()
			if probes != tc.wantProbes {
				t.Errorf("probes = %d, want %d", probes, tc.wantProbes)
			}
			clears, escs := rec.Clears(), rec.Escalations()
			if tc.wantClear != (len(clears) == 1) {
				t.Errorf("clears = %+v, want clear=%v", clears, tc.wantClear)
			} else if tc.wantClear && (clears[0].Reason != "tracker answered ready at start" ||
				len(clears[0].Fingerprints) != 1 || clears[0].Fingerprints[0] != alertKey) {
				t.Errorf("clear = %+v, want reason %q key %q", clears[0], "tracker answered ready at start", alertKey)
			}
			if tc.wantEsc != (len(escs) == 1) {
				t.Errorf("escalations = %+v, want escalate=%v", escs, tc.wantEsc)
			} else if tc.wantEsc && (escs[0].Escalation.Severity != "HIGH" || escs[0].Escalation.Fingerprint != alertKey ||
				!strings.Contains(escs[0].Escalation.Reason, errRefused.Error())) {
				t.Errorf("escalation = %+v, want one HIGH alert under %q naming %q", escs[0], alertKey, errRefused)
			}
		})
	}
}

// TestRunWaitsForTheTrackerAtStart pins the probe runs before "Daemon running".
func TestRunWaitsForTheTrackerAtStart(t *testing.T) {
	t.Parallel()
	rec := &buildCheckoutEnsureRecord{checkout: t.TempDir()}
	notifyRec := notifyfake.New()
	logs, err := buildCheckoutPodRun(t, landingStoreTown(t, landingStoreTrackerRoute),
		func() (string, error) { return buildCheckoutTestSHA, nil }, rec, func(d *Daemon) {
			d.notifier = notifyRec
			d.trackerReadyFn = func(context.Context) error {
				d.logger.Printf("tracker probe called")
				return nil
			}
		})
	if err != nil {
		t.Fatalf("Run = %v, want a pod that started", err)
	}
	probeAt, runningAt := strings.Index(logs, "tracker probe called"), strings.Index(logs, "Daemon running")
	if probeAt < 0 || runningAt < 0 || probeAt >= runningAt || !strings.Contains(logs, "tracker start wait: ready") {
		t.Fatalf("probe at %d, Daemon running at %d; want probe first and ready logged: %q", probeAt, runningAt, logs)
	}
}
