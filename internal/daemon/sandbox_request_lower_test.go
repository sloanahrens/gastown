package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// newSandboxLowerDaemon answers cluster commands in process.
func newSandboxLowerDaemon(cli *fakeCLI) *Daemon {
	return &Daemon{execCmd: cli.run, diskMaint: diskMaintSeams{environ: func() []string { return nil }}}
}

func TestSandboxRequestLowerPatch(t *testing.T) {
	t.Parallel()
	cli := newFakeCLI(nil)
	const pod, kubeconfig = "default--gt-abc", "/sandbox/kubeconfig"
	if err := newSandboxLowerDaemon(cli).lowerSandboxCPURequest(context.Background(), kubeconfig, pod); err != nil {
		t.Fatalf("lowerSandboxCPURequest: %v", err)
	}
	const body = `{"spec":{"containers":[{"name":"agent","resources":{"requests":{"cpu":"10m","memory":"64Mi"}}}]}}`
	want := []string{"--kubeconfig", kubeconfig, "--context", diskMaintSandboxContext, "patch", "pod", pod, "--namespace", "openshell", "--subresource", "resize", "--type", "strategic", "-p", body}
	calls := cli.recorded()
	if len(calls) != 1 {
		t.Fatalf("%d calls, want exactly 1: %v", len(calls), calls)
	}
	if !slices.Equal(calls[0].args, want) {
		t.Errorf("args = %v, want %v", calls[0].args, want)
	}
}

func TestSandboxRequestLowerRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, pod string }{
		{"empty", ""}, {"blank", " \t "}, {"no seat prefix", "gt-abc"}, {"prefix after a space", " default--gt-abc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cli := newFakeCLI(nil)
			if err := newSandboxLowerDaemon(cli).lowerSandboxCPURequest(context.Background(), "/kubeconfig", tc.pod); err == nil {
				t.Fatalf("lowerSandboxCPURequest(%q) = nil, want a refusal", tc.pod)
			}
			if calls := cli.recorded(); len(calls) != 0 {
				t.Errorf("refusing %q ran %d commands", tc.pod, len(calls))
			}
		})
	}
}

func TestSandboxRequestLowerFailed(t *testing.T) {
	t.Parallel()
	const pod = "default--gt-abc"
	cli := newFakeCLI(func([]string) cliReply {
		return cliReply{stderr: "Error from server (Forbidden): pods/resize is forbidden", code: 1}
	})
	err := newSandboxLowerDaemon(cli).lowerSandboxCPURequest(context.Background(), "/kubeconfig", pod)
	if err == nil {
		t.Fatal("a failed patch returned nil, want the refusal")
	}
	if !strings.Contains(err.Error(), pod) {
		t.Errorf("error %q does not name the pod %q", err, pod)
	}
}
