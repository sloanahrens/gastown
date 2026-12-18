package cmd

import (
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// TestKubeconfigPodExecRefuses: each refusal errors before the run step, and its error never repeats the planted marker.
func TestKubeconfigPodExecRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, kubeconfig string
		argv             []string
	}{
		{"an empty kubeconfig", "", []string{"kubectl", "s3cret"}},
		{"a relative kubeconfig", "s3cret", []string{"kubectl"}},
		{"a control character", "/home/ops/\ns3cret", []string{"kubectl"}},
		{"an empty argv", "/home/ops/s3cret", nil},
		{"a non-kubectl argv", "/home/ops/s3cret", []string{"helm", "s3cret"}},
		{"a --context pin", "/home/ops/s3cret", []string{"kubectl", "--context", "s3cret"}},
		{"a --context= pin", "/home/ops/s3cret", []string{"kubectl", "--context=s3cret"}},
		{"a --kubeconfig pin", "/home/ops/s3cret", []string{"kubectl", "--kubeconfig", "s3cret"}},
		{"a --kubeconfig= pin", "/home/ops/s3cret", []string{"kubectl", "--kubeconfig=s3cret"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ran := false
			_, _, err := kubeconfigPodExecWith(tc.kubeconfig, func(*exec.Cmd) error { ran = true; return nil })(t.Context(), tc.argv, nil)
			if err == nil {
				t.Fatal("the refusal returned no error")
			}
			if ran {
				t.Error("the run step was called after a refusal")
			}
			if strings.Contains(err.Error(), "s3cret") {
				t.Errorf("error repeats the marker: %v", err)
			}
		})
	}
}

// TestKubeconfigPodExecRuns: the exec site starts kubectl with --kubeconfig and no --context, and a child
// that exits without a status returns no reply, with its stderr tail scrubbed into the error.
func TestKubeconfigPodExecRuns(t *testing.T) {
	t.Parallel()
	const kubeconfig = "/home/ops/.kube/gt"
	var args []string
	if _, _, err := kubeconfigPodExecWith(kubeconfig, func(cmd *exec.Cmd) error { args = cmd.Args; return nil })(t.Context(), []string{"kubectl", "get", "pods"}, nil); err != nil {
		t.Fatalf("a kubectl argv was refused: %v", err)
	}
	if !slices.Equal(args, []string{"kubectl", "--kubeconfig", kubeconfig, "get", "pods"}) {
		t.Errorf("started argv = %q, want --kubeconfig after kubectl and no --context", args)
	}
	out, status, err := kubeconfigPodExecWith(kubeconfig, func(cmd *exec.Cmd) error {
		fmt.Fprint(cmd.Stdout, "partial")
		fmt.Fprint(cmd.Stderr, "forbidden\ntoken=abc123 now")
		return &exec.ExitError{}
	})(t.Context(), []string{"kubectl", "get", "pods"}, nil)
	if err == nil || !strings.Contains(err.Error(), "forbidden [redacted] now") {
		t.Errorf("error = %v, want the scrubbed stderr tail", err)
	}
	if err != nil && strings.Contains(err.Error(), "abc123") {
		t.Errorf("error carries the credential: %v", err)
	}
	if out != nil || status != 0 {
		t.Errorf("reply = %q, %d; want no reply and status 0 from a child with no exit status", out, status)
	}
}

// TestKubeconfigPodExecStatus: a non-zero exit returns its status, the stdout so far and the scrubbed tail.
// A unit test starts no process, so the status a started child reports goes straight to podExecOutcome.
func TestKubeconfigPodExecStatus(t *testing.T) {
	t.Parallel()
	out, status, err := podExecOutcome(t.Context(), runnerKubeClient, []byte("partial"), []byte("forbidden\ntoken=abc123 now"), 3, errors.New("exit status 3"))
	if status != 3 {
		t.Errorf("status = %d, want 3", status)
	}
	if string(out) != "partial" {
		t.Errorf("stdout = %q, want the stdout so far", out)
	}
	if err == nil || !strings.Contains(err.Error(), "kubectl exited 3: forbidden [redacted] now") {
		t.Errorf("error = %v, want the status and the scrubbed tail", err)
	}
	if err != nil && strings.Contains(err.Error(), "abc123") {
		t.Errorf("error carries the credential: %v", err)
	}
}
