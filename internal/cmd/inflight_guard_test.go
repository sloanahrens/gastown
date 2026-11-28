package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/townflight"
)

func TestInFlightGuard(t *testing.T) { //testpolicy:allow parallel — the cwd is the input under test, so no other test may run beside it
	town := daemonTown(t)
	t.Chdir(town) //testpolicy:allow no-chdir — the cwd is the input under test: no town must not register relative to it
	sling, unsling := lookupCommand(rootCmd, []string{"sling"}), lookupCommand(rootCmd, []string{"unsling"})
	if err := holdInFlight(sling, []string{"bead-1", "rig"}, func() string { return town }); err != nil {
		t.Fatalf("holdInFlight(sling): %v", err)
	}
	paths, err := filepath.Glob(filepath.Join(town, "daemon", "inflight", "*.cmd"))
	var label []byte
	if err == nil && len(paths) == 1 {
		label, err = os.ReadFile(paths[0])
	}
	if err != nil || len(paths) != 1 || string(label) != "gt sling bead-1 rig" {
		t.Fatalf("sling entries = %v, %q, %v; want one gt sling bead-1 rig", paths, label, err)
	}
	if err := holdInFlight(unsling, []string{"bead-1"}, func() string { return town }); err != nil {
		t.Fatalf("holdInFlight(unsling): %v", err)
	}
	if err := holdInFlight(sling, []string{"bead-2"}, func() string { return "" }); err != nil {
		t.Fatalf("holdInFlight(no town): %v", err)
	}
	if paths, err := filepath.Glob(filepath.Join(town, "daemon", "inflight", "*.cmd")); err != nil || len(paths) != 1 {
		t.Fatalf("unlisted command and no town left %v, %v; want the one sling entry", paths, err)
	}
	if err := townflight.StartDrain(town); err != nil {
		t.Fatalf("StartDrain: %v", err)
	}
	if err := holdInFlight(sling, []string{"bead-3"}, func() string { return town }); !errors.Is(err, townflight.ErrDraining) {
		t.Fatalf("holdInFlight while draining = %v, want ErrDraining", err)
	}
}
