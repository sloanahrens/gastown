package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/resourcesampler"
)

func TestRunnerContainerReading(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		reply   cliReply
		want    resourcesampler.RunnerReading
		wantErr string
	}{
		{"reads", cliReply{stdout: "@@ memory.current @@\n10\n@@ memory.peak @@\n20\n@@ memory.max @@\nmax\n@@ memory.stat @@\nanon 25\nfile 40\n@@ cpu.stat @@\nusage_usec 30\n@@ end @@\n"}, resourcesampler.RunnerReading{CurrentBytes: 10, PeakBytes: 20, AnonBytes: 25, CPUUsec: 30}, ""},
		{"failed exec", cliReply{stderr: "warning: stale\nconnection refused\n", code: 1}, resourcesampler.RunnerReading{}, "connection refused"},
		{"unparseable reply", cliReply{stdout: "no markers"}, resourcesampler.RunnerReading{}, "the read prints no memory.current"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cli := newFakeCLIFor(func(cliCall) cliReply { return tt.reply })
			got, err := nodeDiskDaemon(t, cli, nodeDiskPatrol("ctx")).runnerContainerReading(context.Background(), ciCacheExecTarget{runner: ciCacheGateRunner, kubeconfig: "kubeconfig", kubeContext: "ctx", pod: ciCacheTestPod}, "sidecar")
			if (err == nil) != (tt.wantErr == "") || got != tt.want || (err != nil && (!strings.Contains(err.Error(), "sidecar") || !strings.HasSuffix(err.Error(), tt.wantErr))) {
				t.Fatalf("runnerContainerReading = %+v, %v; want %+v, an error naming sidecar and ending %q", got, err, tt.want, tt.wantErr)
			}
			if tt.wantErr != "" {
				return
			}
			wantArgs := []string{"--kubeconfig", "kubeconfig", "--context", "ctx", "exec", "-n", ciCacheGateRunner.namespace, ciCacheTestPod, "-c", "sidecar", "--", "sh", "-c", resourcesampler.RunnerCgroupScript}
			if calls := cli.recorded(); len(calls) != 1 || !slices.Equal(calls[0].args, wantArgs) {
				t.Fatalf("kubectl calls = %+v, want one exec %q", calls, wantArgs)
			}
		})
	}
}
