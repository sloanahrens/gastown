package cmd

import (
	"errors"
	"strings"
	"testing"
)

// TestKubeconfigPodExecCommand: --kubeconfig follows kubectl with no --context pin; refusals build nothing.
func TestKubeconfigPodExecCommand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, kubeconfig string
		argv, want       []string
	}{
		{"a kubectl argv", "/home/ops/.kube/gt", []string{"kubectl", "get", "pods"}, []string{"kubectl", "--kubeconfig", "/home/ops/.kube/gt", "get", "pods"}},
		{"an empty kubeconfig", "", []string{"kubectl"}, nil},
		{"a relative kubeconfig", ".kube/config", []string{"kubectl"}, nil},
		{"a control character", "/home/ops/\n.kube", []string{"kubectl"}, nil},
		{"an empty argv", "/home/ops/.kube/gt", nil, nil},
		{"a non-kubectl argv", "/home/ops/.kube/gt", []string{"helm", "list"}, nil},
	} {
		if got, err := kubeconfigPodExecCommand(tc.kubeconfig, tc.argv); strings.Join(got, " ") != strings.Join(tc.want, " ") || (err == nil) == (tc.want == nil) {
			t.Errorf("%s: command = %q, %v, want %q", tc.name, got, err, tc.want)
		}
	}
}

// TestKubeconfigPodExecExitTail: a non-zero exit keeps stdout and the scrubbed stderr tail; the status comes from podExecOutcome.
func TestKubeconfigPodExecExitTail(t *testing.T) {
	t.Parallel()
	if out, status, err := podExecOutcome(t.Context(), runnerKubeClient, []byte("partial"), []byte("forbidden\ntoken=abc123 now"), 3, errors.New("exit status 3")); status != 3 || string(out) != "partial" || err == nil || !strings.Contains(err.Error(), "kubectl exited 3: forbidden [redacted] now") {
		t.Fatalf("podExecOutcome = %q, %d, %v; want partial, status 3 and the scrubbed tail", out, status, err)
	}
}
