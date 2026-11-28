package daemon

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/townflight"
)

// TestShutdownDrainCommandWait checks the SIGTERM drain waits for a listed
// command: a command alone holds the drain until it ends, and a command still
// held does not hold the drain past its bound (gt-wdgf9p).
func TestShutdownDrainCommandWait(t *testing.T) {
	t.Parallel()
	t.Run("a listed command alone holds the drain until it ends, then the drain logs it", func(t *testing.T) {
		t.Parallel()
		town := drainTown(t)
		release, err := townflight.Register(town, "gt sling")
		if err != nil {
			t.Fatalf("Register = %v", err)
		}
		d, logs := signalTestDaemon(t)
		d.config.TownRoot = town
		d.drainBound = time.Hour
		holdTaken := make(chan struct{})
		d.onDrainHold = func() { close(holdTaken) }
		drained := make(chan os.Signal, 1)
		go func() { drained <- d.drainForShutdown(make(chan os.Signal)) }()

		reached(t, "the drain taking its hold", holdTaken)
		select {
		case sig := <-drained:
			t.Fatalf("%s: the drain returned %v while gt sling was still held", t.Name(), sig)
		default:
		}
		if err := release(); err != nil {
			t.Fatalf("release = %v", err)
		}
		if sig := within(t, signalWait, "the drain after gt sling ends", drained); sig != nil {
			t.Errorf("%s: the drain returned the signal %v, want nil once gt sling ended", t.Name(), sig)
		}
		if !strings.Contains(logs.String(), "commands in flight finished") {
			t.Errorf("%s: the drain did not log that the commands finished:\n%s", t.Name(), logs)
		}
	})

	t.Run("a command still held does not hold the drain past its bound", func(t *testing.T) {
		t.Parallel()
		town := drainTown(t)
		release, err := townflight.Register(town, "gt mail")
		if err != nil {
			t.Fatalf("Register gt mail = %v", err)
		}
		// The drain returns at its bound with gt mail still held; releasing it
		// here ends the wait the drain left behind.
		t.Cleanup(func() {
			if err := release(); err != nil {
				t.Errorf("release gt mail = %v", err)
			}
		})
		d, logs := signalTestDaemon(t)
		d.config.TownRoot = town
		d.drainBound = 10 * time.Millisecond
		drained := make(chan os.Signal, 1)
		go func() { drained <- d.drainForShutdown(make(chan os.Signal)) }()

		if sig := within(t, signalWait, "the drain past its bound", drained); sig != nil {
			t.Errorf("%s: the drain returned the signal %v, want nil at the bound", t.Name(), sig)
		}
		if !strings.Contains(logs.String(), `"gt mail"`) {
			t.Errorf("%s: the drain did not name the held command gt mail:\n%s", t.Name(), logs)
		}
	})
}
