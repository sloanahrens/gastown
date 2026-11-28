package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/townflight"
)

// TestShutdownDrainCommandBound checks the drain names a command it gives up on
// at its bound with exit 137, and writes no such line for one released first.
func TestShutdownDrainCommandBound(t *testing.T) {
	t.Parallel()
	t.Run("a command still held at the bound is named with the exit 137 text", func(t *testing.T) {
		town := drainTown(t)
		release, err := townflight.Register(town, "gt mail")
		if err != nil {
			t.Fatalf("Register gt mail = %v", err)
		}
		d, logs := signalTestDaemon(t)
		d.config.TownRoot = town
		d.drainBound = 10 * time.Millisecond
		done := make(chan struct{})
		go func() { d.drainForShutdown(nil); close(done) }() // nil: no second signal
		within(t, signalWait, "the drain past its bound", done)
		if log := logs.String(); !strings.Contains(log, "gt mail still running after") || !strings.Contains(log, "exit 137") {
			t.Errorf("%s: the bound's line does not name gt mail and exit 137:\n%s", t.Name(), log)
		}
		if err := release(); err != nil {
			t.Errorf("release gt mail = %v", err)
		}
	})

	t.Run("a command released before the bound writes no exit 137 line", func(t *testing.T) {
		town := drainTown(t)
		release, err := townflight.Register(town, "gt sling")
		if err != nil {
			t.Fatalf("Register gt sling = %v", err)
		}
		d, logs := signalTestDaemon(t)
		d.config.TownRoot = town
		d.drainBound = time.Hour
		d.onDrainHold = func() {
			if err := release(); err != nil {
				t.Errorf("release gt sling = %v", err)
			}
		}
		done := make(chan struct{})
		go func() { d.drainForShutdown(nil); close(done) }()
		within(t, signalWait, "the drain after gt sling ends", done)
		if strings.Contains(logs.String(), "exit 137") {
			t.Errorf("%s: the drain named a command as cut although it ended before the bound:\n%s", t.Name(), logs)
		}
	})
}
