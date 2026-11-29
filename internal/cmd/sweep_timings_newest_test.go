package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/sweeprunner"
	"github.com/steveyegge/gastown/internal/tiersweep"
)

// TestSweepTimingsNewest: an empty run writes the newest run that recorded timings
// and names it on errOut; a rig with no recorded run is refused naming it, with
// nothing written to out.
func TestSweepTimingsNewest(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const rig, emptyRig = "gastown", "empty-rig"
	for _, run := range []struct{ id, body string }{{"run-old", "{}\n"}, {"run-new", "{\"tier\":\"unit\"}\n"}} {
		dir := filepath.Join(root, rig, run.id, sweeprunner.LogsDirName)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, tiersweep.TimingsName), []byte(run.body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, emptyRig), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := &config.DaemonPatrolConfig{Patrols: &config.PatrolsConfig{TierSweep: &config.TierSweepConfig{Runner: &config.TierSweepRunnerConfig{OutputRoot: root}}}}

	t.Run("empty run takes the newest", func(t *testing.T) {
		t.Parallel()
		var out, errOut bytes.Buffer
		if err := executeSweepTimings(&out, &errOut, cfg, rig, ""); err != nil {
			t.Fatalf("executeSweepTimings with an empty run: %v", err)
		}
		if got, want := out.String(), "{\"tier\":\"unit\"}\n"; got != want {
			t.Errorf("out = %q, want the newest run's bytes %q", got, want)
		}
		if got, want := errOut.String(), "sweep timings: run run-new\n"; got != want {
			t.Errorf("errOut = %q, want %q", got, want)
		}
	})

	t.Run("no recorded run is refused", func(t *testing.T) {
		t.Parallel()
		var out, errOut bytes.Buffer
		err := executeSweepTimings(&out, &errOut, cfg, emptyRig, "")
		if want := filepath.Join(root, emptyRig); err == nil || !strings.Contains(err.Error(), want) || out.Len() != 0 {
			t.Fatalf("executeSweepTimings on a rig with no recorded run = %v, %d bytes; want an error naming %q and no output", err, out.Len(), want)
		}
	})
}
