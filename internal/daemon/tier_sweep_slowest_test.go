package daemon

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/sweeprunner"
	"github.com/steveyegge/gastown/internal/tiersweep"
)

// TestTierSweepSlowestLines names each tier's slowest packages, slowest first,
// one line per tier.
func TestTierSweepSlowestLines(t *testing.T) {
	t.Parallel()
	// c and e tie at 1m0s and both make the cut; f, the fastest, is left out.
	slowest := map[string]int64{
		"integration ./internal/a": 90000, "integration ./internal/b": 120000,
		"integration ./internal/c": 60000, "integration ./internal/d": 300000,
		"integration ./internal/e": 60000, "integration ./internal/f": 1000,
	}
	t.Run("the five slowest of six, slowest first", func(t *testing.T) {
		t.Parallel()
		want := []string{"tier_sweep: gastown: integration slowest packages: ./internal/d 5m0s, ./internal/b 2m0s, ./internal/a 1m30s, ./internal/c 1m0s, ./internal/e 1m0s"}
		if got := tierSweepSlowestLines("gastown", slowest); !reflect.DeepEqual(got, want) {
			t.Fatalf("tierSweepSlowestLines() = %q, want %q", got, want)
		}
	})
	t.Run("each tier gets its own line", func(t *testing.T) {
		t.Parallel()
		// The race wall rounds to the second; the key with no space is dropped.
		walls := map[string]int64{
			"race ./internal/cmd":        42400,
			"integration ./internal/cmd": 1088000,
			"nospace":                    999000,
		}
		want := []string{
			"tier_sweep: gastown: integration slowest packages: ./internal/cmd 18m8s",
			"tier_sweep: gastown: race slowest packages: ./internal/cmd 42s",
		}
		if got := tierSweepSlowestLines("gastown", walls); !reflect.DeepEqual(got, want) {
			t.Fatalf("tierSweepSlowestLines() = %q, want %q", got, want)
		}
	})
}

const slowestTimings = `{"tier":"integration","package":"./internal/a","wall_ms":90000}
{"tier":"race","package":"./internal/cmd","wall_ms":42400}
`

// slowestRunSpec is run r1 of gastown in a temp root; timings, when not nil, are its timings file.
func slowestRunSpec(t *testing.T, timings []byte) sweeprunner.Spec {
	t.Helper()
	logs := filepath.Join(t.TempDir(), "gastown", "r1", sweeprunner.LogsDirName)
	if timings != nil {
		if err := errors.Join(os.MkdirAll(logs, 0o755), os.WriteFile(filepath.Join(logs, tiersweep.TimingsName), timings, 0o644)); err != nil {
			t.Fatalf("the run's timings file: %v", err)
		}
	}
	return sweeprunner.Spec{Rig: "gastown", RunID: "r1", OutDir: filepath.Dir(logs)}
}

// TestTierSweepLogSlowestPackages logs each tier's slowest packages, or that they are unavailable.
func TestTierSweepLogSlowestPackages(t *testing.T) {
	t.Parallel()
	t.Run("a run with timings logs a line per tier", func(t *testing.T) {
		t.Parallel()
		var logs bytes.Buffer
		d := &Daemon{logger: log.New(&logs, "", 0)}
		d.tierSweepLogSlowestPackages(slowestRunSpec(t, []byte(slowestTimings)))
		want := "tier_sweep: gastown: integration slowest packages: ./internal/a 1m30s\n" +
			"tier_sweep: gastown: race slowest packages: ./internal/cmd 42s\n"
		if got := logs.String(); got != want {
			t.Fatalf("log = %q, want %q", got, want)
		}
	})
	t.Run("a run whose timings path cannot be read says so", func(t *testing.T) {
		t.Parallel()
		spec := slowestRunSpec(t, nil)
		// A directory where the timings file belongs: the path exists but is not a regular file, so the read refuses it.
		timings := filepath.Join(spec.OutDir, sweeprunner.LogsDirName, tiersweep.TimingsName)
		if err := os.MkdirAll(timings, 0o755); err != nil {
			t.Fatalf("the timings path as a directory: %v", err)
		}
		var logs bytes.Buffer
		d := &Daemon{logger: log.New(&logs, "", 0)}
		d.tierSweepLogSlowestPackages(spec)
		if got := logs.Bytes(); !bytes.HasPrefix(got, []byte("tier_sweep: gastown: slowest packages unavailable: ")) || bytes.Contains(got, []byte("slowest packages:")) {
			t.Fatalf("log = %q, want one line saying the slowest packages are unavailable and no slowest-packages line", got)
		}
	})
	t.Run("a run with no timings file logs nothing", func(t *testing.T) {
		t.Parallel()
		// The run left no timings file: there is nothing to report, so the log stays empty.
		var logs bytes.Buffer
		d := &Daemon{logger: log.New(&logs, "", 0)}
		spec := slowestRunSpec(t, nil)
		d.tierSweepLogSlowestPackages(spec)
		if got := logs.String(); got != "" {
			t.Fatalf("log = %q, want nothing for a run with no timings file", got)
		}
	})
}

// TestTierSweepLogsSlowestPackages: a runner stage whose run left timings logs
// its tier's slowest packages (gt-1slzuh). Mutation: drop the call in tierSweepRunnerStageResult and this goes red.
func TestTierSweepLogsSlowestPackages(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, _ := runnerCycleDaemon(t, now, runnerTestConfig(t), "tier-sweep: shell GREEN passed=3 failed=0 skipped=0\n")
	var logs bytes.Buffer
	d.logger = log.New(&logs, "", 0)
	d.tierSweepSeams.launch = func(_ context.Context, _ tierSweepStage, spec sweeprunner.Spec) tierSweepLaunch {
		if err := sweeprunner.Write(spec.OutDir, runnerTestResult(spec, now)); err != nil {
			t.Fatalf("the fake launch writing a result: %v", err)
		}
		logsDir := filepath.Join(spec.OutDir, sweeprunner.LogsDirName)
		if err := errors.Join(os.MkdirAll(logsDir, 0o755), os.WriteFile(filepath.Join(logsDir, tiersweep.TimingsName), []byte(slowestTimings), 0o644)); err != nil {
			t.Fatalf("the fake launch writing the run's timings: %v", err)
		}
		return tierSweepLaunch{exitCode: 0}
	}
	if !d.runTierSweep() {
		t.Fatal("runTierSweep deferred; want a verdict")
	}
	if want := "tier_sweep: gastown: integration slowest packages: ./internal/a 1m30s\n"; !bytes.Contains(logs.Bytes(), []byte(want)) {
		t.Errorf("log missing %q; got:\n%s", want, logs.String())
	}
}
