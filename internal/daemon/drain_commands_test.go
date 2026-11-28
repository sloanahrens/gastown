package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/townflight"
)

// TestShutdownDrainAwaitCommands checks the drain names each command it waits
// for, and gives a channel that closes only once every one has ended. With none
// in flight, or a listing that fails, it gives a nil channel (gt-hlvgtj).
func TestShutdownDrainAwaitCommands(t *testing.T) {
	t.Parallel()
	t.Run("a held command is named in the log and its channel closes on release", func(t *testing.T) {
		t.Parallel()
		town := drainTown(t)
		release, err := townflight.Register(town, "gt sling")
		if err != nil {
			t.Fatalf("Register = %v", err)
		}
		d, logs := signalTestDaemon(t)
		d.config.TownRoot = town
		labels, done := d.awaitCommands()
		if len(labels) != 1 || labels[0] != "gt sling" {
			t.Fatalf("awaitCommands labels = %q, want [gt sling]", labels)
		}
		if done == nil {
			t.Fatal("awaitCommands channel = nil, want one closed when gt sling ends")
		}
		if !strings.Contains(logs.String(), `"gt sling"`) {
			t.Errorf("the drain did not name gt sling; log: %q", logs.String())
		}
		select {
		case <-done:
			t.Fatal("the channel closed while gt sling is still held")
		default:
		}
		if err := release(); err != nil {
			t.Fatalf("release = %v", err)
		}
		within(t, signalWait, "the channel once gt sling ends", done)
	})

	t.Run("with none in flight the channel is nil and nothing is logged", func(t *testing.T) {
		t.Parallel()
		d, logs := signalTestDaemon(t)
		d.config.TownRoot = drainTown(t)
		labels, done := d.awaitCommands()
		if len(labels) != 0 || done != nil {
			t.Fatalf("awaitCommands = %q, %v; want no labels and a nil channel", labels, done)
		}
		if logs.String() != "" {
			t.Errorf("the drain logged with none in flight: %q", logs.String())
		}
	})

	t.Run("a listing error is logged and gives a nil channel", func(t *testing.T) {
		t.Parallel()
		town := drainTown(t)
		// A file where the in-flight directory belongs makes the listing fail
		// with something other than a missing directory.
		if err := os.WriteFile(filepath.Join(town, "daemon", "inflight"), nil, 0o600); err != nil {
			t.Fatalf("writing blocker: %v", err)
		}
		_, listErr := townflight.Pending(town)
		if listErr == nil {
			t.Fatal("townflight.Pending over a blocked in-flight directory = nil error, want one")
		}
		d, logs := signalTestDaemon(t)
		d.config.TownRoot = town
		labels, done := d.awaitCommands()
		if labels != nil || done != nil {
			t.Fatalf("awaitCommands = %q, %v; want nil labels and a nil channel", labels, done)
		}
		if !strings.Contains(logs.String(), listErr.Error()) {
			t.Errorf("the drain did not log the listing error %q; log: %q", listErr, logs.String())
		}
	})
}
