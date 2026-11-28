package daemon

import (
	"bytes"
	"log"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/landworker"
)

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
}
