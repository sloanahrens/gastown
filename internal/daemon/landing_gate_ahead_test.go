package daemon

import (
	"bytes"
	"context"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/landworker"
)

// gateAheadLoopFixture turns the fixture's landing patrol on and makes its rig
// operational, so the loop takes its pass branch rather than skipping, and
// gives the daemon a context the test cancels to stop the loop.
func gateAheadLoopFixture(t *testing.T, d *Daemon) context.CancelFunc {
	t.Helper()
	d.patrolConfig.Patrols.LandingWorker.Enabled = true
	registerTestRigs(t, d.config.TownRoot, map[string]string{"gastown": "ga"})
	d.rigBeadShowFn = func(_, id string) (*beads.Issue, error) { return &beads.Issue{ID: id}, nil }
	ctx, cancel := context.WithCancel(context.Background())
	d.ctx = ctx
	t.Cleanup(cancel)
	return cancel
}

// blockedCar starts a car in slot whose run ends only once the test closes
// release, and reports the channel the run closes as it returns. Both of the
// run's waits take the test's context as a second case, so a test that fails
// before releasing the run still ends it.
func blockedCar(t *testing.T, slot *land.AheadSlot, release <-chan struct{}) <-chan struct{} {
	t.Helper()
	runDone := make(chan struct{})
	if !slot.Start(context.Background(), "gt-b", "head-b", "base-a", func(runCtx context.Context, _ func(string)) (land.AheadGate, error) {
		select {
		case <-runCtx.Done():
		case <-t.Context().Done():
			return land.AheadGate{}, nil
		}
		select {
		case <-release:
			close(runDone)
		case <-t.Context().Done():
			return land.AheadGate{}, nil
		}
		return land.AheadGate{}, nil
	}, nil) {
		t.Fatal("the slot refused the car")
	}
	return runDone
}

// foreignLander is a Worker's Lander the daemon did not build, so gateAheadSlot
// must read no gate-ahead slot from it.
type foreignLander struct{}

func (foreignLander) Land(context.Context, land.Work) (land.Result, error) {
	return land.Result{}, nil
}

// TestWireGateAhead drives the daemon's own rig construction: a rig the
// gate_ahead switch lists comes back with the slot, the CandidateBuilt hook and
// the Worker's GateAhead, GateAheadMin and MainRed wired, while a rig it does
// not list keeps the Lander and Worker exactly as built (gt-cy4tbe).
func TestWireGateAhead(t *testing.T) {
	t.Parallel()

	buildWorker := func(t *testing.T, rigs []string, minReady int) (*Daemon, *landworker.Worker, *bytes.Buffer) {
		t.Helper()
		townRoot := t.TempDir()
		promoteRigConfig(t, townRoot, "gastown", filepath.Join(t.TempDir(), "promote-gastown.key"))
		d := newForgejoPromoteDaemon(t, townRoot, "")
		var logs bytes.Buffer
		d.logger = log.New(&logs, "", 0)
		d.patrolConfig.Patrols.LandingWorker.GateAhead = &config.GateAheadConfig{Rigs: rigs, MinReady: minReady}
		w, err := d.newRigLandingWorker("gastown")
		if err != nil {
			t.Fatalf("newRigLandingWorker: %v", err)
		}
		return d, w, &logs
	}
	landerOf := func(t *testing.T, w *landworker.Worker) *land.Lander {
		t.Helper()
		l, ok := w.Lander.(*land.Lander)
		if !ok {
			t.Fatalf("Lander = %T, want *land.Lander", w.Lander)
		}
		return l
	}

	t.Run("a listed rig's lander and worker are wired", func(t *testing.T) {
		t.Parallel()
		d, w, logs := buildWorker(t, []string{"gastown"}, 3)
		l := landerOf(t, w)

		if l.Ahead2 == nil {
			t.Error("the listed rig's Lander has no AheadSlot")
		}
		if l.CandidateBuilt == nil {
			t.Error("the listed rig's Lander has no CandidateBuilt hook, so nothing starts the car ahead")
		}
		if w.GateAhead == nil {
			t.Error("the listed rig's Worker has no GateAhead")
		}
		if w.GateAheadMin != 3 {
			t.Errorf("GateAheadMin = %d, want the configured min_ready 3", w.GateAheadMin)
		}
		if w.MainRed == nil {
			t.Fatal("the listed rig's Worker has no MainRed, so an unknown main would not deny")
		}
		// MainRed reads the rig's red-main record: a last run past the last
		// green reads red, so the worker refuses to gate ahead.
		if err := RedMainStateStore(d.config.TownRoot, "gastown").Save(landworker.MainState{LastGreen: "green", LastRun: "run"}); err != nil {
			t.Fatalf("write red-main state: %v", err)
		}
		if !w.MainRed() {
			t.Error("MainRed = false for a rig whose last run is past its last green; want true")
		}
		if want := "landing_worker: gastown: gate-ahead on (min_ready 3)"; !strings.Contains(logs.String(), want) {
			t.Errorf("log = %q, want it to contain %q", logs.String(), want)
		}
	})

	t.Run("an unlisted rig's lander and worker are unchanged", func(t *testing.T) {
		t.Parallel()
		_, w, logs := buildWorker(t, []string{"longeye"}, 3)
		l := landerOf(t, w)

		if l.Ahead2 != nil {
			t.Error("the unlisted rig's Lander was given an AheadSlot")
		}
		if l.CandidateBuilt != nil {
			t.Error("the unlisted rig's Lander was given a CandidateBuilt hook")
		}
		if w.GateAhead != nil {
			t.Error("the unlisted rig's Worker was given GateAhead")
		}
		if w.GateAheadMin != 0 {
			t.Errorf("GateAheadMin = %d, want 0", w.GateAheadMin)
		}
		if w.MainRed != nil {
			t.Error("the unlisted rig's Worker was given MainRed")
		}
		if strings.Contains(logs.String(), "gate-ahead on") {
			t.Errorf("the unlisted rig logged the gate-ahead line: %q", logs.String())
		}
	})

	t.Run("stopping the worker closes the slot and ends its run", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d, w, _ := buildWorker(t, []string{"gastown"}, 3)
			slot := landerOf(t, w).Ahead2
			release := make(chan struct{})
			close(release)
			runDone := blockedCar(t, slot, release)
			// The fixture's patrol is off, so the loop's stop is its return at the
			// top: it must not return before the run it closes ends.
			d.landingWorkerLoopWith("gastown", time.Hour, func(context.Context) landworker.Report {
				return landworker.Report{}
			}, slot)
			synctest.Wait()
			select {
			case <-runDone:
			default:
				t.Fatal("the stop returned before the gate-ahead run ended")
			}
			if _, _, _, held := slot.Pending(); held {
				t.Error("the stopped worker left a car in the slot")
			}
		})
	})

	t.Run("a drain reports the rig idle only after the slot is closed", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d, w, _ := buildWorker(t, []string{"gastown"}, 3)
			slot := landerOf(t, w).Ahead2
			cancel := gateAheadLoopFixture(t, d)
			release := make(chan struct{})
			runDone := blockedCar(t, slot, release)
			idleCh := make(chan (<-chan struct{}), 1)
			pass := func(context.Context) landworker.Report {
				// The drain goes on while the pass runs, so its idle can only
				// be reported once the pass count is given back.
				idleCh <- d.landingHolds.hold(landingHoldUpgradeRestart)
				return landworker.Report{}
			}
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				d.landingWorkerLoopWith("gastown", time.Hour, pass, slot)
			}()
			// Each wait settles the bubble, then reads without blocking. The
			// run stays in the slot until release is closed, so a drain that
			// gave the pass count back before closing it reports the rig idle
			// at the first idle read.
			synctest.Wait()
			var idle <-chan struct{}
			select {
			case idle = <-idleCh:
			default:
				t.Fatal("the pass never took the drain's hold")
			}
			synctest.Wait()
			select {
			case <-idle:
				t.Fatal("the drain reported the rig idle while the gate-ahead run was still in flight")
			default:
			}
			close(release)
			synctest.Wait()
			select {
			case <-runDone:
			default:
				t.Fatal("the gate-ahead run did not end after release was closed")
			}
			select {
			case <-idle:
			default:
				t.Fatal("the drain did not report the rig idle after the gate-ahead run ended")
			}
			cancel()
			synctest.Wait()
			select {
			case <-stopped:
			default:
				t.Fatal("the worker did not stop after the daemon context was cancelled")
			}
		})
	})

	t.Run("a pass that returns with no hold leaves no car and ends its run", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d, w, _ := buildWorker(t, []string{"gastown"}, 3)
			slot := landerOf(t, w).Ahead2
			cancel := gateAheadLoopFixture(t, d)
			// The run ends as soon as it is cancelled, so the pass's close has
			// nothing to wait for: a pass that closes the slot empties it before
			// the loop reaches its interval.
			release := make(chan struct{})
			close(release)
			runDone := blockedCar(t, slot, release)
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				d.landingWorkerLoopWith("gastown", time.Hour, func(context.Context) landworker.Report {
					return landworker.Report{}
				}, slot)
			}()
			// The loop ran its pass, closed the slot and reached its interval;
			// every goroutine in the bubble is now blocked.
			synctest.Wait()
			if _, _, _, held := slot.Pending(); held {
				t.Error("the pass returned with a car still in the slot")
			}
			select {
			case <-runDone:
			default:
				t.Fatal("the pass returned before the gate-ahead run ended")
			}
			cancel()
			synctest.Wait()
			select {
			case <-stopped:
			default:
				t.Fatal("the worker did not stop after the daemon context was cancelled")
			}
		})
	})

	t.Run("gateAheadSlot reports a slot only for the daemon's Lander", func(t *testing.T) {
		t.Parallel()
		_, listed, _ := buildWorker(t, []string{"gastown"}, 3)
		if got, want := gateAheadSlot(listed), landerOf(t, listed).Ahead2; got != want {
			t.Errorf("gateAheadSlot for the listed rig = %p, want the Lander's slot %p", got, want)
		}
		_, unlisted, _ := buildWorker(t, []string{"longeye"}, 3)
		if got := gateAheadSlot(unlisted); got != nil {
			t.Errorf("gateAheadSlot for the unlisted rig = %p, want nil", got)
		}
		foreign := &landworker.Worker{Lander: foreignLander{}}
		if got := gateAheadSlot(foreign); got != nil {
			t.Errorf("gateAheadSlot for a foreign Lander = %p, want nil", got)
		}
	})
}
