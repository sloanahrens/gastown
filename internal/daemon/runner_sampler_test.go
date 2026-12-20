package daemon

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/steveyegge/gastown/internal/resourcesampler"
)

func TestRunnerSamplerRecord(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 12, 0, 56, 7, 0, time.UTC)
	reading := func(cpu int64) resourcesampler.RunnerReading {
		return resourcesampler.RunnerReading{CurrentBytes: 1 << 30, PeakBytes: 2 << 30, CPUUsec: cpu}
	}
	newDaemon := func(t *testing.T) (*runnerSampler, string) {
		d := nodeDiskDaemon(t, newFakeCLIFor(func(cliCall) cliReply { return cliReply{} }), nodeDiskPatrol("ctx"))
		return newRunnerSampler(d), filepath.Join(d.config.TownRoot, ".runtime", "metrics")
	}
	t.Run("two calls", func(t *testing.T) {
		t.Parallel()
		s, metrics := newDaemon(t)
		require.NoError(t, s.record(ciCacheGateRunner, "dind", reading(1_000_000), now))
		dep := ciCacheGateRunner.deployment
		rows := sandboxSamplerDayRows(t, metrics, now)
		if len(rows) != 2 || rows[0].Component != dep+"-dind" || rows[1].Component != dep+"-dind-peak" || rows[0].CPUPct != nil || rows[1].CPUPct != nil {
			t.Fatalf("first rows = %+v, want %s-dind and %s-dind-peak without cpu_pct", rows, dep, dep)
		}
		require.NoError(t, s.record(ciCacheGateRunner, "dind", reading(31_000_000), now.Add(time.Minute)))
		rows = sandboxSamplerDayRows(t, metrics, now)
		if len(rows) != 4 || rows[2].CPUPct == nil || *rows[2].CPUPct != 50 {
			t.Fatalf("second rows = %+v, want a fourth row carrying cpu_pct 50", rows)
		}
	})
	t.Run("append fails", func(t *testing.T) {
		t.Parallel()
		s, metrics := newDaemon(t)
		require.NoError(t, os.MkdirAll(filepath.Dir(metrics), 0o755))
		require.NoError(t, os.WriteFile(metrics, nil, 0o644))
		require.ErrorContains(t, s.record(ciCacheGateRunner, "dind", reading(1_000_000), now), "dind")
		require.NoError(t, os.Remove(metrics))
		require.NoError(t, s.record(ciCacheGateRunner, "dind", reading(31_000_000), now.Add(time.Minute)))
		if rows := sandboxSamplerDayRows(t, metrics, now); len(rows) != 2 || rows[0].CPUPct != nil {
			t.Fatalf("rows after failed append = %+v, want two rows without cpu_pct", rows)
		}
	})
}
