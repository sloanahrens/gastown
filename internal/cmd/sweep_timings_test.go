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

func TestSweepTimingsWrite(t *testing.T) {
	t.Parallel()
	const rig, run = "gastown", "gastown-2f3a9c11-tiers"
	timings := []byte("{\"tier\":\"unit\"}\n{\"tier\":\"race\"}\n")
	root := t.TempDir()
	logs := filepath.Join(root, rig, run, sweeprunner.LogsDirName)
	if err := os.MkdirAll(logs, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logs, tiersweep.TimingsName), timings, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.DaemonPatrolConfig{Patrols: &config.PatrolsConfig{TierSweep: &config.TierSweepConfig{Runner: &config.TierSweepRunnerConfig{OutputRoot: root}}}}

	var out, errOut bytes.Buffer
	if err := executeSweepTimings(&out, &errOut, cfg, rig, run); err != nil {
		t.Fatalf("executeSweepTimings: %v", err)
	}
	if !bytes.Equal(out.Bytes(), timings) {
		t.Errorf("out = %q, want the file's bytes unchanged", out.String())
	}
	if got, want := errOut.String(), "sweep timings: run "+run+"\n"; got != want {
		t.Errorf("errOut = %q, want %q", got, want)
	}

	refusals := []struct {
		name, run, wantErr string
		cfg                *config.DaemonPatrolConfig
	}{
		{"no runner", run, "sweep output root", &config.DaemonPatrolConfig{Patrols: &config.PatrolsConfig{TierSweep: &config.TierSweepConfig{}}}},
		{"missing run", "gastown-missing", "read run timings", cfg},
		{"run with a separator", "gastown/../x", "not one path segment", cfg},
	}
	for _, tt := range refusals {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out, errOut bytes.Buffer
			err := executeSweepTimings(&out, &errOut, tt.cfg, rig, tt.run)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("executeSweepTimings error = %v, want one containing %q", err, tt.wantErr)
			}
			if out.Len() != 0 {
				t.Errorf("out = %q, want nothing written", out.String())
			}
		})
	}

	t.Run("failed write to out", func(t *testing.T) {
		t.Parallel()
		if err := executeSweepTimings(failingWriter{}, &bytes.Buffer{}, cfg, rig, run); err == nil {
			t.Error("a failed write to out returned nil")
		}
	})
}
