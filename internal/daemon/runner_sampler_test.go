package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	agentconfig "github.com/steveyegge/gastown/internal/config"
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
		if len(rows) != 3 || rows[0].Component != dep+"-dind" || rows[1].Component != dep+"-dind-peak" || rows[2].Component != dep+"-dind-anon" || rows[0].CPUPct != nil || rows[1].CPUPct != nil {
			t.Fatalf("first rows = %+v, want %s-dind, %s-dind-peak and %s-dind-anon without cpu_pct", rows, dep, dep, dep)
		}
		require.NoError(t, s.record(ciCacheGateRunner, "dind", reading(31_000_000), now.Add(time.Minute)))
		rows = sandboxSamplerDayRows(t, metrics, now)
		if len(rows) != 6 || rows[3].CPUPct == nil || *rows[3].CPUPct != 50 {
			t.Fatalf("second rows = %+v, want the second call's current row carrying cpu_pct 50", rows)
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
		if rows := sandboxSamplerDayRows(t, metrics, now); len(rows) != 3 || rows[0].CPUPct != nil {
			t.Fatalf("rows after failed append = %+v, want three rows without cpu_pct", rows)
		}
	})
}

func TestRunnerSamplerSampleRunner(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 12, 0, 56, 7, 0, time.UTC)
	dep := ciCacheGateRunner.deployment
	podList := `{"items":[{"metadata":{"name":"` + ciCacheTestPod + `"},"status":{"containerStatuses":[{"name":"dind","state":{"running":{}}},{"name":"runner","state":{"running":{}}}]}}]}`
	const cgroup = "@@ memory.current @@\n10\n@@ memory.peak @@\n20\n@@ memory.max @@\nmax\n@@ memory.stat @@\nanon 15\n@@ cpu.stat @@\nusage_usec 30\n@@ end @@\n"
	for _, tt := range []struct {
		name      string
		pods      cliReply
		failExec  string
		wantExecs []string
		wantRows  []string
		wantErr   string
	}{
		{"both containers", cliReply{stdout: podList}, "", []string{"dind", "runner"}, []string{dep + "-dind", dep + "-dind-peak", dep + "-dind-anon", dep + "-runner", dep + "-runner-peak", dep + "-runner-anon"}, ""},
		{"dind exec fails", cliReply{stdout: podList}, "dind", []string{"dind", "runner"}, []string{dep + "-runner", dep + "-runner-peak", dep + "-runner-anon"}, "dind container"},
		{"pod listing fails", cliReply{stderr: "boom\n", code: 1}, "", nil, nil, "the runner's pods could not be read"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cli := newFakeCLIFor(func(c cliCall) cliReply {
				if slices.Contains(c.args, "get") {
					return tt.pods
				}
				if c.args[slices.Index(c.args, "-c")+1] == tt.failExec {
					return cliReply{stderr: "container not running\n", code: 1}
				}
				return cliReply{stdout: cgroup}
			})
			d := nodeDiskDaemon(t, cli, nodeDiskPatrol("ctx"))
			err := newRunnerSampler(d).sampleRunner(context.Background(), ciCacheGateRunner, "kubeconfig", ciCacheTestContext, now)
			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.wantErr)
			}
			var gets int
			var execs []string
			for _, c := range cli.recorded() {
				if slices.Contains(c.args, "get") {
					gets++
				} else {
					execs = append(execs, c.args[slices.Index(c.args, "-c")+1])
				}
			}
			if gets != 1 || !slices.Equal(execs, tt.wantExecs) {
				t.Fatalf("kubectl: %d pod listings and execs into %v; want one listing and execs into %v", gets, execs, tt.wantExecs)
			}
			var components []string
			for _, row := range sandboxSamplerDayRows(t, filepath.Join(d.config.TownRoot, ".runtime", "metrics"), now) {
				components = append(components, row.Component)
			}
			if !slices.Equal(components, tt.wantRows) {
				t.Fatalf("rows = %v, want %v", components, tt.wantRows)
			}
		})
	}
}

func TestRunnerSamplerTick(t *testing.T) {
	t.Parallel()
	const cgroup = "@@ memory.current @@\n10\n@@ memory.peak @@\n20\n@@ memory.max @@\nmax\n@@ memory.stat @@\nanon 15\n@@ cpu.stat @@\nusage_usec 30\n@@ end @@\n"
	t.Run("no kubernetes runner", func(t *testing.T) {
		t.Parallel()
		cli := newFakeCLIFor(func(cliCall) cliReply { return cliReply{} })
		require.NoError(t, newRunnerSampler(nodeDiskDaemon(t, cli, &DaemonPatrolConfig{})).tick(context.Background()))
		require.Empty(t, cli.recorded())
	})
	t.Run("kubernetes runner without context", func(t *testing.T) {
		t.Parallel()
		cli := newFakeCLIFor(func(cliCall) cliReply { return cliReply{} })
		require.ErrorIs(t, newRunnerSampler(nodeDiskDaemon(t, cli, nodeDiskPatrol(""))).tick(context.Background()), errCICacheTrimNoContext)
		require.Empty(t, cli.recorded())
	})
	t.Run("gate listing fails, aux still sampled", func(t *testing.T) {
		t.Parallel()
		f := newCICacheFixture(t, agentconfig.DiskMaintenanceModeApply)
		f.pods, f.exec = cliReply{stderr: "boom\n", code: 1}, cliReply{stdout: cgroup}
		require.ErrorContains(t, newRunnerSampler(f.d).tick(context.Background()), "runner sampler: "+ciCacheGateRunner.deployment+": ")
		rows := sandboxSamplerDayRows(t, filepath.Join(f.d.config.TownRoot, ".runtime", "metrics"), f.now)
		if len(rows) != 6 || !slices.EqualFunc(rows, []string{"dind", "dind-peak", "dind-anon", "runner", "runner-peak", "runner-anon"}, func(r resourcesampler.Row, c string) bool { return r.Component == ciCacheAuxDeployment+"-"+c }) {
			t.Fatalf("rows = %+v, want the aux runner's dind and runner current, peak and anon rows", rows)
		}
		if got := f.callsWith("get pods "); len(got) != 2 || !slices.Contains(got[0].args, ciCacheGateRunner.podLabel()) || !slices.Contains(got[1].args, ciCacheAuxRunner.podLabel()) {
			t.Fatalf("pod listings = %+v, want gate then aux", got)
		}
	})
}
