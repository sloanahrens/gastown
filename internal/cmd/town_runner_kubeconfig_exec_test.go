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
	type refusal struct {
		name, kubeconfig string
		argv             []string
	}
	tests := []refusal{
		{"an empty kubeconfig", "", []string{"kubectl", "s3cret"}},
		{"a relative kubeconfig", "s3cret", []string{"kubectl"}},
		{"a control character", "/home/ops/\ns3cret", []string{"kubectl"}},
		{"an empty argv", "/home/ops/s3cret", nil},
		{"a non-kubectl argv", "/home/ops/s3cret", []string{"helm", "s3cret"}},
	}
	for _, flag := range []string{"--kubeconfig", "--context", "--server", "-s", "--user", "--cluster", "--token", "--as", "--as-group"} {
		tests = append(tests,
			refusal{flag + " value", "/home/ops/s3cret", []string{"kubectl", flag, "s3cret"}},
			refusal{flag + "=value", "/home/ops/s3cret", []string{"kubectl", flag + "=s3cret"}},
		)
	}
	for _, tc := range tests {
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
// that fails returns no reply, with its stderr tail scrubbed into the error.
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
		return errors.New("exit status 3")
	})(t.Context(), []string{"kubectl", "get", "pods"}, nil)
	if err == nil {
		t.Fatal("a failing child returned no error")
	}
	if !strings.Contains(err.Error(), "exit status 3") || !strings.Contains(err.Error(), "forbidden [redacted] now") {
		t.Errorf("error = %v, want the child's exit status and the scrubbed stderr tail", err)
	}
	if strings.Contains(err.Error(), "abc123") {
		t.Errorf("error carries the credential: %v", err)
	}
	if out != nil || status != 0 {
		t.Errorf("reply = %q, %d; want no reply and status 0 from a child with no exit status", out, status)
	}
}
